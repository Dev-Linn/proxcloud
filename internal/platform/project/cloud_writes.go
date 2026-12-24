package project

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httputil"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"

	"github.com/mutex-solutions/proxcloud/internal/cloud"
	"github.com/mutex-solutions/proxcloud/internal/cloud/client"
	"github.com/mutex-solutions/proxcloud/internal/cloud/providers"
	"github.com/mutex-solutions/proxcloud/internal/cloud/pve"
	"github.com/mutex-solutions/proxcloud/internal/platform/audit"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
	"github.com/mutex-solutions/proxcloud/internal/platform/paging"
	"github.com/mutex-solutions/proxcloud/internal/platform/rbac"
	"github.com/mutex-solutions/proxcloud/internal/platform/user"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
)

// cloud_writes.go = the client write surface (client cloud-resource create/delete/action),
// project-membership + project:cloud_resource:manage gated. Proxmox, kamaji and dbaas fork to
// their own services; ceph-s3 bucket writes + cache go through providers.WriteService over the
// project's ceph client.

// resolveServiceID picks the externalService a project cloud call runs against. An explicit choice
// — the FE's `x-service-id` header, else `?serviceId=` — must name a service the project is attached
// to: anything else is a 400 (errNotAttached), decided before any provider is touched. Falling back
// to the default would run the call on another provider (#215: a BUCKET create for an S3 store the
// project was never attached to went to Proxmox). Only when the request names no service does it
// default: a Proxmox service, else the project's first attached one. A `serviceId` parameter that
// is there and empty is a 400 too. ("", nil) = the project has no cloud service (the callers'
// no-service guard).
func (h *Handler) resolveServiceID(r *http.Request, p *Project) (string, error) {
	// `?serviceId=` with no value is a choice that went missing on the caller's side, not a request for the default:
	// defaulting would run the call on Proxmox and answer for a provider the caller never meant.
	if q := r.URL.Query(); q.Has("serviceId") && q.Get("serviceId") == "" {
		return "", httpx.BadRequest("serviceId must not be empty")
	}
	explicit := ""
	for _, id := range []string{r.Header.Get("x-service-id"), r.URL.Query().Get("serviceId")} {
		if id == "" {
			continue
		}
		if !p.HasService(id) {
			return "", errNotAttached(id)
		}
		if explicit == "" { // the header wins over the query when both name attached services
			explicit = id
		}
	}
	if explicit != "" {
		return explicit, nil
	}
	ids := p.ServiceIDs()
	if len(ids) == 0 {
		return "", nil
	}
	// No explicit service → prefer a Proxmox one. A ceph-s3 provider serves ONLY object-store
	// (a kamaji provider ONLY kubernetes clusters, a dbaas provider ONLY databases), so the
	// generic cloud reads that fall through here (images, flavors, servers, networks) belong to
	// the compute provider. Object-store/k8s/database callers either send x-service-id (from the
	// Location picker) or resolve the service from the resource itself.
	for _, id := range ids {
		if es, err := h.esSvc.Get(r.Context(), id); err == nil && es != nil && es.IsProxmox() {
			return id, nil
		}
	}
	return ids[0], nil // ceph/kamaji/dbaas-only project
}

// echoableServiceID is what errNotAttached repeats back: a service id's own alphabet (externalservice's
// serviceIDRe), so a header carrying anything else is not reflected into the answer.
var echoableServiceID = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

// errNotAttached refuses a request that names a service the project is not attached to (a provider
// registered after the project was created stays unattached until an operator attaches it).
func errNotAttached(id string) error {
	if !echoableServiceID.MatchString(id) {
		return httpx.BadRequest("Project is not attached to the requested service")
	}
	return httpx.BadRequest("Project is not attached to service " + id)
}

// tenantWriteService builds the bucket WriteService for a ceph-s3 provider — the
// only kind that still writes through this seam (proxmox/kamaji/dbaas fork before
// reaching it).
func (h *Handler) tenantWriteService(ctx context.Context, w http.ResponseWriter, p *Project, svcID string) (*providers.WriteService, string, bool) {
	es, err := h.esSvc.Get(ctx, svcID)
	if err != nil || es == nil {
		httpx.Err(w, http.StatusServiceUnavailable, http.StatusServiceUnavailable, "cloud service not available")
		return nil, "", false
	}
	region := p.ServiceRegion(svcID)
	if region == "" {
		region = h.defaultRegion
	}
	if !es.IsObjectStore() {
		h.fail(w, httpx.BadRequest("Resource writes are not supported on this provider"))
		return nil, "", false
	}
	cc, err := h.cephClientForProject(ctx, es, p, region)
	if err != nil {
		httpx.Err(w, http.StatusServiceUnavailable, http.StatusServiceUnavailable, "cloud client not ready")
		return nil, "", false
	}
	return providers.NewWriteService(cc, h.cloud), region, true
}

// failWebsite maps the static-website surface's errors: asking a non-S3 bucket for a website is a
// client mistake (400 with the reason), not a server fault. Everything else goes through the normal error path.
func (h *Handler) failWebsite(w http.ResponseWriter, err error) {
	if errors.Is(err, client.ErrWebsiteUnsupported) {
		h.fail(w, httpx.BadRequest("This object storage does not offer static website hosting"))
		return
	}
	h.fail(w, err)
}

// cephClientForProject builds a ceph-s3 CloudClient scoped to the project's RGW tenant-user, using the
// project's stored S3 keys (cephcred) for data I/O + the provider's admin keys for stats. Errors when the
// project has no stored credential (not provisioned onto this ceph service) or the store is unwired.
func (h *Handler) cephClientForProject(ctx context.Context, es *externalservice.ExternalService, p *Project, region string) (*client.Client, error) {
	if h.cephCreds == nil {
		return nil, fmt.Errorf("ceph credential store not configured")
	}
	cred, err := h.cephCreds.Get(ctx, p.ID, es.ID)
	if err != nil {
		return nil, err
	}
	if cred == nil {
		return nil, fmt.Errorf("project is not provisioned on the ceph object-store service")
	}
	return es.ObjectClient(ctx, region, cred.AccessKey, cred.SecretKey, cred.RGWUID)
}

// cloudResourceList handles POST /api/v1/project/{id}/resource?type=
// → the project's cached cloud resources, filtered by type. Project-membership-gated (read).
func (h *Handler) cloudResourceList(w http.ResponseWriter, r *http.Request) {
	u, ok := h.principal(w, r)
	if !ok {
		return
	}
	proj, ok := h.project(w, r, u, rbac.ProjectCloudResourceRead)
	if !ok {
		return
	}
	typ := r.URL.Query().Get("type")
	// Types that need a read-through refresh or a non-project scope before the cache answers.
	switch typ {
	case cloud.TypeKubernetesCluster:
		// Read-through refresh: the services-sync cron runs every 15 minutes, far too stale for
		// a provisioning cluster (ArgoCD already Healthy while the UI still shows Degraded /
		// 0 ready nodes). Best-effort — the cache below is the answer either way.
		h.refreshKamajiClusters(r.Context(), proj)
	case cloud.TypeDatabaseCluster:
		// Same read-through for provisioning databases (endpoint appears minutes after create).
		h.refreshDbaasClusters(r.Context(), proj)
	case cloud.TypeSandbox:
		// Sandboxes start in seconds and end at their timeout: the cache must follow live.
		h.refreshSandboxes(r.Context(), proj)
	case cloud.TypeKeypair:
		// KEYPAIR is a USER-scoped identity resource (blank projectId — see providers/write.go),
		// so FindAllByProjectID below never returns it. List by user (same uid the create path
		// stamps on cr.UserID), like resourceStats counts it.
		uid := u.ID
		if uid == "" {
			uid = u.Sub
		}
		pg, ok := paging.FromRequest(w, r)
		if !ok {
			return
		}
		if pg.Active {
			kps, next, prev, err := h.cloud.PageByUserAndType(r.Context(), uid, cloud.TypeKeypair, pg)
			if err != nil {
				h.fail(w, err)
				return
			}
			httpx.CursorList(w, kps, pg.Limit, next, prev)
			return
		}
		kps, err := h.cloud.FindAllByUserID(r.Context(), uid)
		if err != nil {
			h.fail(w, err)
			return
		}
		out := make([]cloud.CloudResource, 0, len(kps))
		for _, cr := range kps {
			if cr.Type == cloud.TypeKeypair {
				out = append(out, cr)
			}
		}
		httpx.List(w, r, out)
		return
	}
	pg, ok := paging.FromRequest(w, r)
	if !ok {
		return
	}
	if pg.Active {
		out, next, prev, err := h.cloud.PageByProjectAndType(r.Context(), proj.ID, typ, pg)
		if err != nil {
			h.fail(w, err)
			return
		}
		h.stampServerEgress(r.Context(), proj.ID, stampRows(out))
		httpx.CursorList(w, out, pg.Limit, next, prev)
		return
	}
	resources, err := h.cloud.FindAllByProjectID(r.Context(), proj.ID)
	if err != nil {
		h.fail(w, err)
		return
	}
	out := make([]cloud.CloudResource, 0, len(resources))
	for _, cr := range resources {
		if typ != "" && cr.Type != typ {
			continue
		}
		out = append(out, cr)
	}
	h.stampServerEgress(r.Context(), proj.ID, stampRows(out))
	httpx.List(w, r, out)
}

// resourceOwnedBy is the project-scoped ownership gate (§5/§7): a cloudResource is usable by a
// request only when it exists AND belongs to the acting project. A nil row (a raw/uncached id) or a
// row owned by another project is rejected, so a read/mutate/delete never runs against an id with
// no project binding.
func resourceOwnedBy(cr *cloud.CloudResource, projectID string) bool {
	return cr != nil && cr.ProjectID == projectID
}

// ownedResource loads a cloudResource cache doc by id and confirms it belongs to proj. ok=false for
// a miss, a non-cache raw id, or another project's resource — the caller 404s instead of acting on
// a raw externalId.
func (h *Handler) ownedResource(ctx context.Context, resourceID string, proj *Project) (*cloud.CloudResource, bool) {
	cr, _ := h.cloud.FindByID(ctx, resourceID)
	if !resourceOwnedBy(cr, proj.ID) {
		return nil, false
	}
	return cr, true
}

// ownedKeypair resolves a USER-scoped KEYPAIR (blank projectId — see providers/write.go, where
// create stamps userId instead) and authorizes it by the caller's user id, so a user can only act
// on their OWN keypair. This is the identity-resource analogue of resourceOwnedBy: keypairs never
// carry a projectId, so the project-scoped gate can never match them.
func (h *Handler) ownedKeypair(ctx context.Context, resourceID string, u *user.User) (*cloud.CloudResource, bool) {
	cr, _ := h.cloud.FindByID(ctx, resourceID)
	uid := u.ID
	if uid == "" {
		uid = u.Sub
	}
	if !keypairOwnedByUser(cr, uid) {
		return nil, false
	}
	return cr, true
}

// keypairOwnedByUser is the user-scoped ownership gate for KEYPAIR: a keypair carries no projectId
// and belongs to the user that minted it, so authorize strictly by a non-empty userId match (a
// blank uid must never match, else it would authorize across users).
func keypairOwnedByUser(cr *cloud.CloudResource, uid string) bool {
	return cr != nil && cr.Type == cloud.TypeKeypair && cr.ProjectID == "" &&
		uid != "" && cr.UserID == uid
}

func (h *Handler) cloudGet(w http.ResponseWriter, r *http.Request) {
	u, ok := h.principal(w, r)
	if !ok {
		return
	}
	proj, ok := h.project(w, r, u, rbac.ProjectCloudResourceRead)
	if !ok {
		return
	}
	resourceID := chi.URLParam(r, "resourceId")
	cr, err := h.cloud.FindByID(r.Context(), resourceID)
	if err != nil {
		h.fail(w, err)
		return
	}
	if cr != nil && cr.ProjectID != proj.ID {
		cr = nil
	}
	if cr == nil {
		h.fail(w, httpx.NotFound("Resource not found"))
		return
	}
	// Best-effort live refresh — never fail the read if the cloud is unreachable.
	if es, eerr := h.esSvc.Get(r.Context(), cr.ServiceID); eerr == nil && es != nil {
		reconciled := false // a list's read-through ran for the row: it is read again below
		switch {
		case es.IsProxmox() && cr.Type == cloud.TypeServer:
			if ps, perr := h.pveFor(es); perr == nil {
				h.pveRefreshServerRow(r.Context(), ps, proj, cr)
			}
		case es.IsObjectStore() && cr.Type == cloud.TypeBucket:
			if cc, ok := h.tryTenantClient(r.Context(), proj, cr.ServiceID); ok {
				h.refreshBucketCache(r.Context(), cc, cr)
			}
		case es.IsKamaji() && cr.Type == cloud.TypeKubernetesCluster:
			// The list's read-through: without it the row is as old as the last services sync, and a node group
			// change shows up to 15 minutes late.
			h.refreshKamajiClusters(r.Context(), proj)
			reconciled = true
		case es.IsDbaas() && cr.Type == cloud.TypeDatabaseCluster:
			// The list's read-through, for the row's own service: without it a new database reads PENDING until the
			// next list or services sync (up to 15 minutes).
			h.refreshDbaasService(r.Context(), proj, es)
			reconciled = true
		}
		if reconciled {
			if fresh, ferr := h.cloud.FindByID(r.Context(), cr.ID); ferr == nil {
				// No row: the refresh found the resource gone and archived it. A failed re-read keeps the cached row.
				if fresh == nil {
					h.fail(w, httpx.NotFound("Resource not found"))
					return
				}
				cr = fresh
			}
		}
	}
	// Attach the monthly price (the FE server-detail Pricing tab reads model.vps.pricePlan). Set
	// AFTER the refresh/persist so the computed preview isn't written to the cache.
	h.attachPricePlan(r.Context(), proj, cr)
	h.stampServerEgress(r.Context(), proj.ID, []*cloud.CloudResource{cr})
	httpx.OK(w, *cr)
}

// tryTenantClient builds a tenant-scoped cloud client, returning ok=false (no error written) on any
// failure — for best-effort live reads where the cached resource is the fallback.
func (h *Handler) tryTenantClient(ctx context.Context, p *Project, svcID string) (*client.Client, bool) {
	es, err := h.esSvc.Get(ctx, svcID)
	if err != nil || es == nil {
		return nil, false
	}
	region := p.ServiceRegion(svcID)
	if region == "" {
		region = h.defaultRegion
	}
	// ceph-s3 is the only kind with a client here (proxmox goes through pve.Service).
	if !es.IsObjectStore() {
		return nil, false
	}
	cc, err := h.cephClientForProject(ctx, es, p, region)
	if err != nil {
		return nil, false
	}
	return cc, true
}

// ErrProjectDeleting refuses creates and actions on a project on its way out: teardown lists what exists once, so anything
// made after that would stay behind with nothing to remove it. Deletes stay open.
var ErrProjectDeleting = httpx.NewError(http.StatusConflict, http.StatusConflict, "This project is being deleted")

// errProjectDisabled refuses what would add usage to a DISABLED project: metering, the sync and rating cover only ENABLED ones,
// so anything started here would run free. An operator's disable only the operator lifts. The other sentence has to be true
// for every other cause (a profile that is suspended, not active yet or missing, or nothing any more), so it claims no debt.
func errProjectDisabled(p *Project) error {
	const keep = " You can still read, stop and delete its resources."
	if p.DisabledByOperator {
		return httpx.NewError(http.StatusConflict, http.StatusConflict,
			"This project was suspended by your platform operator: nothing can be created or started until they enable it again. Contact your operator."+keep)
	}
	return httpx.NewError(http.StatusConflict, http.StatusConflict,
		"This project is suspended or not active: nothing can be created or started until it is active. Open or reload the project in the console and check Billing for missing billing details, a missing payment method, unpaid bills or a low balance, or contact your platform operator."+keep)
}

// refuseNewUsage is the gate of whatever adds to a project: a create, an upload, a new key.
func refuseNewUsage(p *Project) error {
	switch {
	case p.Deleting():
		return ErrProjectDeleting
	case p.IsDisabled():
		return errProjectDisabled(p)
	}
	return nil
}

// allowedWhileDisabled is every action a DISABLED project keeps: reads, and what lowers its usage or clears the way for a
// delete. An allow-list, so an action added later is refused until someone decides otherwise. Reads go by name: every action
// reading state is called GET_, LIST_, SHOW_ or IS_, and DOWNLOAD reads an object.
func allowedWhileDisabled(action string, data map[string]any) bool {
	if action == "INVOKEACTION" {
		action = strings.ToUpper(strAny(data["action"]))
	}
	for _, read := range []string{"GET_", "LIST_", "SHOW_", "IS_"} {
		if strings.HasPrefix(action, read) {
			return true
		}
	}
	switch action {
	case "DOWNLOAD",
		"STOP", "SHUTOFF", "SHUTDOWN",
		"DETACH", "DETACH_PUBLIC_NETWORK", "DISABLE_PROTECTION",
		"DELETE_SNAPSHOT", "DELETE_BACKUP", "DELETE_OBJECT",
		"DISABLE_WEBSITE", "MAKE_BUCKET_PRIVATE", "REVOKE_KEY":
		return true
	}
	return false
}

// cloudTypeName is the form of every cloud resource type (cloud.Type*): capitals and underscores, at most 40 bytes.
var cloudTypeName = regexp.MustCompile(`^[A-Z][A-Z_]{0,39}$`)

// createRecorder is the writer of one cloud create: it keeps the status answered and the error behind the answer
// (httpx.WriteError tells it), for cloudCreateFailed.
type createRecorder struct {
	middleware.WrapResponseWriter
	err error
}

func (c *createRecorder) Failed(err error) { c.err = err }

// cloudCreateFailed writes the audit event of a create that was refused or failed, whatever the resource type: without
// it only a create that worked leaves a trace, and an operator cannot see that a tenant was turned away, nor why. body
// is the request, read for the type and the name alone (the rest may hold secrets). errorMessage is what the tenant
// was answered; internalReason is the backend's own error, which only an operator's query returns (audit.Filter).
func (h *Handler) cloudCreateFailed(u *user.User, p *Project, rec *createRecorder, body []byte) {
	status := rec.Status()
	if status < http.StatusBadRequest {
		return
	}
	var req providers.CreateRequest
	_ = json.Unmarshal(body, &req)
	// Both come from a request that was refused, perhaps for what they are: a type that is not the name of one is
	// left out, and the name is cut, as are the answer (it may quote the request) and the reason, so that a refused
	// create cannot store what it likes in the audit log.
	if !cloudTypeName.MatchString(req.Type) {
		req.Type = ""
	}
	cut := func(s string, n int) string {
		if len(s) > n {
			s = strings.ToValidUTF8(s[:n], "")
		}
		return s
	}
	ev := newCloudResourceEvent(u, p, "CLOUD_RESOURCE_CREATE", "", &cloud.CloudResource{Type: req.Type, Data: req.Data})
	ev.ResourceDisplayName = cut(ev.ResourceDisplayName, 255)
	delete(ev.ResourceMetadata, "cacheId")
	ev.ResourceMetadata["httpStatus"] = status
	ev.Outcome, ev.ErrorMessage = audit.OutcomeFailure, http.StatusText(status)
	var he *httpx.HTTPError
	switch {
	case errors.As(rec.err, &he):
		ev.ErrorMessage = he.Msg
		if he.Cause != nil {
			ev.InternalReason = he.Cause.Error()
		}
	case rec.err != nil:
		ev.ErrorMessage, ev.InternalReason = "internal.error", rec.err.Error()
	}
	ev.ErrorMessage, ev.InternalReason = cut(ev.ErrorMessage, 1000), cut(ev.InternalReason, 2000)
	h.audit.LogAsync(ev)
}

// maxCreateBody caps the body of a create. The largest field of any create is a server's user data (64 KiB).
const maxCreateBody = 1 << 20

func (h *Handler) cloudCreate(w http.ResponseWriter, r *http.Request) {
	u, ok := h.principal(w, r)
	if !ok {
		return
	}
	proj, ok := h.project(w, r, u, rbac.ProjectCloudResourceManage)
	if !ok {
		return
	}
	// From here on a create that does not succeed leaves a FAILURE audit event (cloudCreateFailed). The body is read
	// whole, for its type and name and for the Idempotency-Key's hash: a create is JSON of a few kilobytes, and
	// one over maxCreateBody is refused here instead of being passed on in part.
	head, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxCreateBody))
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			httpx.Err(w, http.StatusRequestEntityTooLarge, http.StatusRequestEntityTooLarge, "The request body is too large")
		} else {
			h.fail(w, httpx.BadRequest("invalid request body"))
		}
		return
	}
	r.Body = io.NopCloser(bytes.NewReader(head))
	finish, handled := h.idempotentCreate(w, r, proj, head)
	if handled {
		return
	}
	rec := &createRecorder{WrapResponseWriter: middleware.NewWrapResponseWriter(w, r.ProtoMajor)}
	var answer bytes.Buffer
	rec.Tee(&answer)
	defer func() { finish(rec.Status(), answer.Bytes()) }()
	defer func() { h.cloudCreateFailed(u, proj, rec, head) }()
	w = rec
	if err := refuseNewUsage(proj); err != nil {
		h.fail(w, err)
		return
	}
	svcID, err := h.resolveServiceID(r, proj)
	if err != nil {
		h.fail(w, err)
		return
	}
	if svcID == "" {
		h.fail(w, httpx.BadRequest("Project has no cloud service"))
		return
	}
	// A SANDBOX create that names no service goes to the project's sandbox service (the default
	// resolution prefers Proxmox, which cannot create sandboxes). Peeks the type only, in the head read above.
	if r.Header.Get("x-service-id") == "" && r.URL.Query().Get("serviceId") == "" {
		var peek struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(head, &peek) == nil && peek.Type == cloud.TypeSandbox {
			if id := h.sandboxServiceOf(r.Context(), proj); id != "" {
				svcID = id
			}
		}
	}
	// A volume or an image of a server is made on that server's provider, whatever service the request names: its quota
	// and its volume types count, and another Proxmox has another server under the same VM number.
	if id := h.serviceOfNamedServer(r.Context(), proj, head); id != "" {
		svcID = id
	}
	// sandbox: SANDBOX creates go through the sandbox service (a Sandbox CR on the sandbox cluster).
	if es, err := h.esSvc.Get(r.Context(), svcID); err == nil && es != nil && es.IsSandbox() {
		var req providers.CreateRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			h.fail(w, httpx.BadRequest("invalid request body"))
			return
		}
		h.sandboxCreate(w, r, u, proj, es, req)
		return
	}
	// kamaji managed-k8s: KUBERNETES_CLUSTER creates go through the kamaji service
	// (Application CR on the management cluster), not the bucket WriteService.
	if es, err := h.esSvc.Get(r.Context(), svcID); err == nil && es != nil && es.IsKamaji() {
		var req providers.CreateRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			h.fail(w, httpx.BadRequest("invalid request body"))
			return
		}
		h.kamajiCreate(w, r, u, proj, es, req)
		return
	}
	// dbaas managed databases: DATABASE_CLUSTER creates go through the dbaas service
	// (Application CR on the DB cluster), not the bucket WriteService.
	if es, err := h.esSvc.Get(r.Context(), svcID); err == nil && es != nil && es.IsDbaas() {
		var req providers.CreateRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			h.fail(w, httpx.BadRequest("invalid request body"))
			return
		}
		h.dbaasCreate(w, r, u, proj, es, req)
		return
	}
	// truenas: file shares.
	if es, err := h.esSvc.Get(r.Context(), svcID); err == nil && es != nil && es.IsTrueNAS() {
		var req providers.CreateRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			h.fail(w, httpx.BadRequest("invalid request body"))
			return
		}
		h.shareCreate(w, r, u, proj, es, req)
		return
	}
	// powerdns: DNS zones.
	if es, err := h.esSvc.Get(r.Context(), svcID); err == nil && es != nil && es.IsPowerDNS() {
		var req providers.CreateRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			h.fail(w, httpx.BadRequest("invalid request body"))
			return
		}
		h.zoneCreate(w, r, u, proj, es, req)
		return
	}
	// proxmox: SERVER/KEYPAIR/… creates go through the pve service (clone-from-template on
	// the PVE cluster), not the bucket WriteService.
	if es, err := h.esSvc.Get(r.Context(), svcID); err == nil && es != nil && es.IsProxmox() {
		var req providers.CreateRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			h.fail(w, httpx.BadRequest("invalid request body"))
			return
		}
		h.pveCreate(w, r, u, proj, es, req.Type, req.Data)
		return
	}
	ws, region, ok := h.tenantWriteService(r.Context(), w, proj, svcID)
	if !ok {
		return
	}
	var req providers.CreateRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		h.fail(w, httpx.BadRequest("invalid request body"))
		return
	}
	if req.Data == nil {
		req.Data = map[string]any{}
	}
	if req.Type == cloud.TypeBucket {
		if herr := bucketNameErr(strAny(req.Data["bucketName"])); herr != nil {
			h.fail(w, herr)
			return
		}
	}
	uid := u.ID
	if uid == "" {
		uid = u.Sub
	}
	cr, err := ws.Create(r.Context(), svcID, region, proj.ID, uid, req)
	if err != nil {
		// The ceph-s3 bucket namespace is GLOBAL (no RGW tenants — see client.ObjectStoreConfig), so a name may
		// already be owned by this or another project. That is a client-correctable conflict, not a 500.
		if errors.Is(err, client.ErrBucketNameTaken) {
			h.fail(w, httpx.NewError(http.StatusConflict, http.StatusConflict,
				"Bucket name is already taken — S3 bucket names are globally unique"))
			return
		}
		if errors.Is(err, client.ErrProjectQuotaExceeded) {
			h.fail(w, httpx.NewError(http.StatusConflict, http.StatusConflict, err.Error()))
			return
		}
		if errors.Is(err, client.ErrObjectStoreBusy) {
			httpx.Err(w, http.StatusServiceUnavailable, http.StatusServiceUnavailable, err.Error())
			return
		}
		h.fail(w, err)
		return
	}
	h.cloudResourceAudit(u, proj, "CLOUD_RESOURCE_CREATE", "", cr)
	httpx.OK(w, *cr)
}

// cloudDeleteTimeout bounds one delete end to end once it no longer follows its request: the longest backend delete
// (a server with a replica and its disks) and the archive of the row.
const cloudDeleteTimeout = 20 * time.Minute

// detachedDelete is the request on a context that keeps its values, no longer ends with the client's connection and
// ends by itself after cloudDeleteTimeout.
func detachedDelete(r *http.Request) (*http.Request, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), cloudDeleteTimeout)
	return r.WithContext(ctx), cancel
}

// deleteType reads the optional ?type= of a cloud delete: the type the caller means to delete, "" when it names
// none. The typed MCP delete tools send it, so that a wrong id of another type is refused (409) instead of destroying
// that resource. A value that is not the name of a type is a 400, not a type that matches no row.
func deleteType(q url.Values) (string, *httpx.HTTPError) {
	if !q.Has("type") {
		return "", nil
	}
	t := q.Get("type")
	if !cloudTypeName.MatchString(t) {
		return "", httpx.BadRequest("type must be a resource type in capitals, such as SERVER")
	}
	return t, nil
}

func (h *Handler) cloudDelete(w http.ResponseWriter, r *http.Request) {
	u, ok := h.principal(w, r)
	if !ok {
		return
	}
	proj, ok := h.project(w, r, u, rbac.ProjectCloudResourceManage)
	if !ok {
		return
	}
	svcID, err := h.resolveServiceID(r, proj)
	if err != nil {
		h.fail(w, err)
		return
	}
	if svcID == "" {
		h.fail(w, httpx.BadRequest("Project has no cloud service"))
		return
	}
	wantType, herr := deleteType(r.URL.Query())
	if herr != nil {
		h.fail(w, herr)
		return
	}
	// The FE passes the cloudResource CACHE id. §7: require an OWNED cache row and delete by ITS
	// externalId — never fall back to the raw param, or a caller could delete another project's
	// resource (WriteService.Delete resolves by {serviceId, externalId} with no project filter).
	resourceID := chi.URLParam(r, "resourceId")
	// A project-owned cache row, OR a USER-scoped KEYPAIR (blank projectId — see providers/write.go),
	// which resourceOwnedBy can't match; authorize the latter by the caller's user id so a user only
	// ever deletes their own. Either way WriteService.Delete keys on {serviceId, externalId}.
	cr, owned := h.ownedResource(r.Context(), resourceID, proj)
	if !owned {
		cr, owned = h.ownedKeypair(r.Context(), resourceID, u)
	}
	if owned {
		if wantType != "" && wantType != cr.Type {
			h.fail(w, httpx.NewError(http.StatusConflict, http.StatusConflict, "This resource is a "+cr.Type+", not a "+wantType+". Nothing was deleted"))
			return
		}
		// A delete is not the client's to abandon half way: the backend destroys the resource whatever happens to
		// the connection, and a row that is not archived after it goes on being billed for a VM that is gone. So
		// the whole delete, the archive of the row included, runs on its own clock.
		var cancel context.CancelFunc
		r, cancel = detachedDelete(r)
		defer cancel()
		// Delete against the resource's OWN service (see cloudAction) — a header-resolved id could name
		// the other object-store backend, and WriteService.Delete keys on {serviceId, externalId}.
		if cr.ServiceID != "" {
			svcID = cr.ServiceID
		}
		// kamaji managed-k8s cluster: Application delete cascades the chart; archive the cache row.
		if cr.Type == cloud.TypeKubernetesCluster {
			if es, err := h.esSvc.Get(r.Context(), svcID); err == nil && es != nil && es.IsKamaji() {
				if err := h.kamajiDelete(r.Context(), es, proj, cr); err != nil {
					h.fail(w, err)
					return
				}
				h.cloudResourceAudit(u, proj, "CLOUD_RESOURCE_DELETE", "", cr)
				httpx.Accepted(w)
				return
			}
		}
		// dbaas managed database: same Application-delete cascade (the LB Service delete tears
		// down the database's load balancer).
		if cr.Type == cloud.TypeDatabaseCluster {
			if es, err := h.esSvc.Get(r.Context(), svcID); err == nil && es != nil && es.IsDbaas() {
				if err := h.dbaasDelete(r.Context(), es, proj, cr); err != nil {
					h.fail(w, err)
					return
				}
				h.cloudResourceAudit(u, proj, "CLOUD_RESOURCE_DELETE", "", cr)
				httpx.Accepted(w)
				return
			}
		}
		// sandbox: delete the CR (its pod goes with it), end the row; billing stops at the delete.
		if cr.Type == cloud.TypeSandbox {
			if es, err := h.esSvc.Get(r.Context(), svcID); err == nil && es != nil && es.IsSandbox() {
				if err := h.sandboxKill(r.Context(), u, es, proj, cr); err != nil {
					h.sandboxFail(w, err)
					return
				}
				h.cloudResourceAudit(u, proj, "CLOUD_RESOURCE_DELETE", "", cr)
				httpx.Accepted(w)
				return
			}
		}
		// powerdns: the zone, then the row.
		if es, err := h.esSvc.Get(r.Context(), svcID); err == nil && es != nil && es.IsPowerDNS() {
			if err := h.zoneDelete(r.Context(), es, proj, cr); err != nil {
				h.fail(w, err)
				return
			}
			if err := h.cloud.DeleteAndArchive(r.Context(), cr, time.Now().UTC()); err != nil {
				h.fail(w, err)
				return
			}
			h.cloudResourceAudit(u, proj, "CLOUD_RESOURCE_DELETE", "", cr)
			httpx.Accepted(w)
			return
		}
		// truenas: the share, its SMB user and the dataset, then the row.
		if es, err := h.esSvc.Get(r.Context(), svcID); err == nil && es != nil && es.IsTrueNAS() {
			if err := h.shareDelete(r.Context(), es, proj, cr); err != nil {
				h.fail(w, err)
				return
			}
			if err := h.cloud.DeleteAndArchive(r.Context(), cr, time.Now().UTC()); err != nil {
				h.fail(w, err)
				return
			}
			h.cloudResourceAudit(u, proj, "CLOUD_RESOURCE_DELETE", "", cr)
			httpx.Accepted(w)
			return
		}
		// proxmox: destroy via the pve service, then archive the cache row here.
		if es, err := h.esSvc.Get(r.Context(), svcID); err == nil && es != nil && es.IsProxmox() {
			if cr.Type == cloud.TypeNetwork {
				// pveDeleteNetwork archives the row itself, inside the share-access lock.
				if h.pveDeleteNetwork(r.Context(), w, es, proj, cr) {
					h.cloudResourceAudit(u, proj, "CLOUD_RESOURCE_DELETE", "", cr)
					httpx.Accepted(w)
				}
				return
			}
			if herr := h.pveApplianceGuard(r.Context(), es, proj, cr); herr != nil {
				h.fail(w, herr)
				return
			}
			if err := h.pveDeleteResource(r.Context(), es, proj, cr, r.URL.Query().Get("deleteVolumes") == "true"); err != nil {
				var he *httpx.HTTPError
				if !errors.As(err, &he) {
					he = pveVolumeErr(err)
				}
				h.fail(w, he)
				return
			}
			now := time.Now().UTC()
			if err := h.cloud.DeleteAndArchive(r.Context(), cr, now); err != nil {
				h.fail(w, err)
				return
			}
			h.cloudResourceAudit(u, proj, "CLOUD_RESOURCE_DELETE", "", cr)
			httpx.Accepted(w)
			return
		}
		ws, _, ok := h.tenantWriteService(r.Context(), w, proj, svcID)
		if !ok {
			return
		}
		if err := ws.Delete(r.Context(), svcID, cr.ExternalID); err != nil {
			if errors.Is(err, client.ErrBucketNotEmpty) {
				h.fail(w, httpx.NewError(http.StatusConflict, http.StatusConflict, err.Error()))
				return
			}
			h.fail(w, err)
			return
		}
		h.cloudResourceAudit(u, proj, "CLOUD_RESOURCE_DELETE", "", cr)
		httpx.Accepted(w)
		return
	}
	// No live-listed types exist on this fork — an unknown cache id is simply gone.
	h.fail(w, httpx.NotFound("Resource not found"))
}

// cloudBulkAction handles the collection-level action (NO resourceId):
// POST /api/v1/project/{id}/cloud/action {type, action, data} with x-service-id/x-region-id →
// CustomActionResponse {result}. Serves the create-server wizard's catalog actions from the
// Proxmox provider (flavor catalog + project templates, see pveBulkAction). Unknown actions
// return an empty result (non-fatal).
func (h *Handler) cloudBulkAction(w http.ResponseWriter, r *http.Request) {
	u, ok := h.principal(w, r)
	if !ok {
		return
	}
	proj, ok := h.project(w, r, u, rbac.ProjectCloudResourceRead)
	if !ok {
		return
	}
	var req struct {
		Type   string         `json:"type"`
		Action string         `json:"action"`
		Data   map[string]any `json:"data"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		h.fail(w, httpx.BadRequest("invalid request body"))
		return
	}
	svcID, err := h.resolveServiceID(r, proj)
	if err != nil {
		h.fail(w, err)
		return
	}
	// proxmox: catalog feeds come from the flavor catalog + template config.
	if es, err := h.esSvc.Get(r.Context(), svcID); err == nil && es != nil && es.IsProxmox() {
		if h.pveBulkAction(w, r, proj, es, req.Action) {
			return
		}
		httpx.OK(w, map[string]any{"result": []any{}})
		return
	}
	// truenas: what the create dialog should say before a share is made (D9 of the production acceptance).
	if es, err := h.esSvc.Get(r.Context(), svcID); err == nil && es != nil && es.IsTrueNAS() && req.Action == "LIST_SHARE_WARNINGS" {
		httpx.OK(w, map[string]any{"result": h.shareReachWarnings(r.Context(), proj, es)})
		return
	}
	// Non-proxmox providers (ceph-s3/kamaji/dbaas) serve no catalog bulk actions.
	var result any = []any{}
	httpx.OK(w, map[string]any{"result": result})
}

type cloudActionRequest struct {
	Action string         `json:"action"`
	Type   string         `json:"type"`
	Data   map[string]any `json:"data"`
}

// Only database SET_BACKUP needs the original JSON number. A float64 round
// trip can turn a fraction just over the retention limit into exactly 30.
// Leave all other actions on the ordinary decoder (in particular parameters
// and sizes, whose adapters consume float64 values).
func decodeCloudAction(r io.Reader, resourceType string, req *cloudActionRequest) error {
	if resourceType != cloud.TypeDatabaseCluster {
		return json.NewDecoder(r).Decode(req)
	}
	// Decode the entire envelope normally first. This preserves the existing
	// behavior on repeated data objects and rejects overflow even in nested
	// values. Re-read only when we need the exact numeric token.
	var body bytes.Buffer
	if err := json.NewDecoder(io.TeeReader(r, &body)).Decode(req); err != nil {
		return err
	}
	if _, numeric := req.Data["retentionDays"].(float64); req.Action != "SET_BACKUP" || !numeric {
		return nil
	}
	var exact cloudActionRequest
	dec := json.NewDecoder(&body)
	dec.UseNumber()
	if err := dec.Decode(&exact); err != nil {
		return err
	}
	req.Data["retentionDays"] = exact.Data["retentionDays"]
	return nil
}

// cloudAction handles POST /cloud/{resourceId}/action with
// {action, data}. The FE passes the cloudResource CACHE doc id (not the externalId), so the
// resource is resolved by FindByID and must be owned by the project. Provider-specific actions
// fork first (bucket settings, kamaji, dbaas, proxmox); the rest are ceph-s3 object actions.
func (h *Handler) cloudAction(w http.ResponseWriter, r *http.Request) {
	u, ok := h.principal(w, r)
	if !ok {
		return
	}
	proj, ok := h.project(w, r, u, rbac.ProjectCloudResourceManage)
	if !ok {
		return
	}
	if proj.Deleting() {
		h.fail(w, ErrProjectDeleting)
		return
	}
	svcID, err := h.resolveServiceID(r, proj)
	if err != nil {
		h.fail(w, err)
		return
	}
	if svcID == "" {
		h.fail(w, httpx.BadRequest("Project has no cloud service"))
		return
	}
	// §5: require an OWNED cache row before acting. A raw external id (not a cache doc) or a row
	// owned by another project must never become the action target — both READ and mutating actions
	// would otherwise run against an id with no project binding.
	resourceID := chi.URLParam(r, "resourceId")
	cr, ok := h.ownedResource(r.Context(), resourceID, proj)
	if !ok {
		h.fail(w, httpx.NotFound("Resource not found"))
		return
	}
	// The action targets THIS resource, so it must run against the service the resource actually lives on
	// — not whatever x-service-id the request happened to carry (a header-resolved service can point at
	// another provider of the project).
	if cr.ServiceID != "" {
		svcID = cr.ServiceID
	}
	externalID := cr.ExternalID
	var req cloudActionRequest
	if err := decodeCloudAction(r.Body, cr.Type, &req); err != nil {
		h.fail(w, httpx.BadRequest("invalid request body"))
		return
	}
	if proj.IsDisabled() && !allowedWhileDisabled(req.Action, req.Data) {
		h.fail(w, errProjectDisabled(proj))
		return
	}

	// ceph-s3 bucket configuration + per-key grants (GET_SETTINGS, SET_VERSIONING, SET_QUOTA, …).
	// Handled first: they act on THIS bucket and already run against cr.ServiceID.
	audited := func(handle func(http.ResponseWriter) bool) bool {
		return runAudited(w, r.ProtoMajor, req.Action, handle, func() {
			h.cloudResourceAudit(u, proj, "CLOUD_RESOURCE_ACTION", req.Action, cr)
		})
	}
	if audited(func(w http.ResponseWriter) bool {
		return h.bucketSettingsAction(w, r, proj, svcID, externalID, req.Action, req.Data)
	}) {
		return
	}

	if cr.Type == cloud.TypeShare {
		if es, err := h.esSvc.Get(r.Context(), svcID); err == nil && es != nil && es.IsTrueNAS() {
			if audited(func(w http.ResponseWriter) bool { return h.shareAction(w, r, proj, es, cr, req.Action, req.Data) }) {
				return
			}
		}
		h.fail(w, httpx.BadRequest("Unknown share action"))
		return
	}
	if cr.Type == cloud.TypeDNSZone {
		if es, err := h.esSvc.Get(r.Context(), svcID); err == nil && es != nil && es.IsPowerDNS() {
			if h.zoneAction(w, r, u, proj, es, cr, req.Action, req.Data) {
				return
			}
		}
		h.fail(w, httpx.BadRequest("Unknown zone action"))
		return
	}

	// kamaji managed-k8s cluster actions (GET_KUBECONFIG, UPGRADE, SET_NODE_GROUPS) — same
	// act-on-THIS-resource rule, against the resource's own (kamaji) service.
	if cr.Type == cloud.TypeKubernetesCluster {
		if es, err := h.esSvc.Get(r.Context(), svcID); err == nil && es != nil {
			if audited(func(w http.ResponseWriter) bool { return h.kamajiAction(w, r, proj, es, cr, req.Action, req.Data) }) {
				return
			}
		}
	}

	// dbaas managed database actions (GET_CONNECTION_INFO, RESIZE, SCALE_REPLICAS, …).
	if cr.Type == cloud.TypeDatabaseCluster {
		if es, err := h.esSvc.Get(r.Context(), svcID); err == nil && es != nil {
			if audited(func(w http.ResponseWriter) bool { return h.dbaasAction(w, r, proj, es, cr, req.Action, req.Data) }) {
				return
			}
		}
	}

	// sandbox actions (EXEC, GET_LOGS, SET_TIMEOUT, SET_NETWORK, REFRESH), against the sandbox's own service.
	if cr.Type == cloud.TypeSandbox {
		if es, err := h.esSvc.Get(r.Context(), svcID); err == nil && es != nil {
			if audited(func(w http.ResponseWriter) bool { return h.sandboxAction(w, r, proj, es, cr, req.Action, req.Data) }) {
				return
			}
		}
		h.fail(w, httpx.BadRequest("Unknown sandbox action"))
		return
	}

	// proxmox: power/resize/rename/console — dispatched off the resource's own service.
	if es, err := h.esSvc.Get(r.Context(), svcID); err == nil && es != nil && es.IsProxmox() {
		if h.pveAction(w, r, u, proj, es, cr, req.Action, req.Data) {
			return
		}
		h.fail(w, httpx.BadRequest(fmt.Sprintf("action %q is not supported on a Proxmox provider", req.Action)))
		return
	}

	// READ actions — return live data, no cache mutation.
	switch req.Action {
	case "LIST_OBJECTS":
		// Object-storage explore: the bucket's objects/folders.
		// data.folderName scopes to a sub-path. Empty on error/empty bucket.
		objs := []map[string]any{}
		if cc, ok := h.tryTenantClient(r.Context(), proj, svcID); ok {
			if list, err := cc.ListBucketObjects(r.Context(), externalID, strAny(req.Data["folderName"])); err == nil {
				objs = list
			}
		}
		httpx.OK(w, map[string]any{"result": objs})
		return
	case "IS_BUCKET_PUBLIC":
		// Object-storage: the bucket's read ACL → public?
		pub := false
		if cc, ok := h.tryTenantClient(r.Context(), proj, svcID); ok {
			if v, err := cc.IsBucketPublic(r.Context(), externalID); err == nil {
				pub = v
			}
		}
		httpx.OK(w, map[string]any{"result": pub})
		return
	case "LIST_APIS":
		// Object-storage: the bucket's S3 access URLs (s3Apis).
		s3Apis := []string{}
		if cc, ok := h.tryTenantClient(r.Context(), proj, svcID); ok {
			if s3, err := cc.BucketAPIs(r.Context(), externalID); err == nil {
				s3Apis = s3
			}
		}
		httpx.OK(w, map[string]any{"result": map[string]any{"s3Apis": s3Apis}})
		return
	case "GET_WEBSITE":
		// Object-storage (ceph-s3 only): the bucket's static-website state
		// {enabled, indexDocument, errorDocument, url, publicObjects}.
		cc, ok := h.tryTenantClient(r.Context(), proj, svcID)
		if !ok {
			httpx.Err(w, http.StatusServiceUnavailable, http.StatusServiceUnavailable, "cloud client not ready")
			return
		}
		site, err := cc.GetBucketWebsite(r.Context(), externalID)
		if err != nil {
			h.failWebsite(w, err)
			return
		}
		httpx.OK(w, map[string]any{"result": site})
		return
	case "DOWNLOAD":
		// Object-storage: mint a short-lived download token (DOWNLOAD) + return its URL. The FE
		// opens result.url → GET /api/v1/download/{token} streams the object.
		if h.downloads == nil {
			h.fail(w, httpx.NewError(http.StatusServiceUnavailable, http.StatusServiceUnavailable, "download not configured"))
			return
		}
		tok, err := h.downloads.Create(r.Context(), &cloud.CloudDownload{
			Type: cloud.DownloadTypeObject, ServiceID: svcID, ProjectID: proj.ID, ExternalID: externalID,
			Metadata: map[string]string{"objectName": strAny(req.Data["objectName"])},
		})
		if err != nil {
			h.fail(w, err)
			return
		}
		url := strings.TrimRight(h.apiBaseURL, "/") + "/api/v1/download/" + tok.ID
		httpx.OK(w, map[string]any{"result": map[string]any{"url": url}})
		return
	case "CREATE_FOLDER":
		// Object-storage: create a pseudo-folder marker (createFolder). The
		// FE sends data.folderName. noContent → empty result.
		cc, ok := h.tryTenantClient(r.Context(), proj, svcID)
		if !ok {
			httpx.Err(w, http.StatusServiceUnavailable, http.StatusServiceUnavailable, "cloud client not ready")
			return
		}
		if err := cc.CreateFolder(r.Context(), externalID, strAny(req.Data["folderName"])); err != nil {
			h.fail(w, err)
			return
		}
		httpx.OK(w, map[string]any{"result": map[string]any{}})
		return
	case "ENABLE_WEBSITE":
		// Object-storage (ceph-s3 only): serve the bucket as a static website.
		// data{indexDocument?, errorDocument?} (index defaults to index.html).
		// ⚠ This ALSO makes every object in the bucket anonymously readable (bucket policy on
		// s3:GetObject) — the result carries publicObjects:true so the UI states it plainly.
		cc, ok := h.tryTenantClient(r.Context(), proj, svcID)
		if !ok {
			httpx.Err(w, http.StatusServiceUnavailable, http.StatusServiceUnavailable, "cloud client not ready")
			return
		}
		site, err := cc.EnableBucketWebsite(r.Context(), externalID,
			strAny(req.Data["indexDocument"]), strAny(req.Data["errorDocument"]))
		if err != nil {
			h.failWebsite(w, err)
			return
		}
		h.cloudResourceAudit(u, proj, "CLOUD_RESOURCE_ACTION", req.Action, cr)
		httpx.OK(w, map[string]any{"result": site})
		return
	case "DISABLE_WEBSITE":
		// Object-storage (ceph-s3 only): stop serving the website AND remove the public-read policy.
		cc, ok := h.tryTenantClient(r.Context(), proj, svcID)
		if !ok {
			httpx.Err(w, http.StatusServiceUnavailable, http.StatusServiceUnavailable, "cloud client not ready")
			return
		}
		if err := cc.DisableBucketWebsite(r.Context(), externalID); err != nil {
			h.failWebsite(w, err)
			return
		}
		h.cloudResourceAudit(u, proj, "CLOUD_RESOURCE_ACTION", req.Action, cr)
		httpx.OK(w, map[string]any{"result": &client.BucketWebsite{}})
		return
	case "DELETE_OBJECT":
		// Object-storage: delete an object (or folder + contents) by name (DELETE_OBJECT,
		// startsWith). Then refresh the bucket's size/count cache.
		cc, ok := h.tryTenantClient(r.Context(), proj, svcID)
		if !ok {
			httpx.Err(w, http.StatusServiceUnavailable, http.StatusServiceUnavailable, "cloud client not ready")
			return
		}
		if err := cc.DeleteBucketObject(r.Context(), externalID, strAny(req.Data["objectName"])); err != nil {
			h.fail(w, err)
			return
		}
		h.refreshBucketCache(r.Context(), cc, cr)
		httpx.OK(w, map[string]any{"result": map[string]any{}})
		return
	case "UPDATE_OBJECT":
		// Object-storage: update an object's metadata (UPDATE_OBJECT). Returns the refreshed cr.
		cc, ok := h.tryTenantClient(r.Context(), proj, svcID)
		if !ok {
			httpx.Err(w, http.StatusServiceUnavailable, http.StatusServiceUnavailable, "cloud client not ready")
			return
		}
		if err := cc.UpdateBucketObject(r.Context(), externalID, strAny(req.Data["objectName"]), strMap(req.Data["metadata"])); err != nil {
			h.fail(w, err)
			return
		}
		h.refreshBucketCache(r.Context(), cc, cr)
		httpx.OK(w, map[string]any{"result": bucketResult(cr)})
		return
	case "UPDATE_BUCKET_METADATA":
		// Object-storage: update the bucket's metadata (UPDATE_BUCKET_METADATA). Returns cr.
		cc, ok := h.tryTenantClient(r.Context(), proj, svcID)
		if !ok {
			httpx.Err(w, http.StatusServiceUnavailable, http.StatusServiceUnavailable, "cloud client not ready")
			return
		}
		if err := cc.UpdateBucketMetadata(r.Context(), externalID, strMap(req.Data["metadata"])); err != nil {
			h.fail(w, err)
			return
		}
		h.refreshBucketCache(r.Context(), cc, cr)
		httpx.OK(w, map[string]any{"result": bucketResult(cr)})
		return
	case "MAKE_BUCKET_PUBLIC":
		// Object-storage: grant public read (.r:*,.rlistings — makeBucketPublic). result=true.
		cc, ok := h.tryTenantClient(r.Context(), proj, svcID)
		if !ok {
			httpx.Err(w, http.StatusServiceUnavailable, http.StatusServiceUnavailable, "cloud client not ready")
			return
		}
		if err := cc.SetBucketRead(r.Context(), externalID, ".r:*,.rlistings"); err != nil {
			h.fail(w, err)
			return
		}
		httpx.OK(w, map[string]any{"result": true})
		return
	case "MAKE_BUCKET_PRIVATE":
		// Object-storage: remove public read (makeBucketPrivate, ""). result=false.
		cc, ok := h.tryTenantClient(r.Context(), proj, svcID)
		if !ok {
			httpx.Err(w, http.StatusServiceUnavailable, http.StatusServiceUnavailable, "cloud client not ready")
			return
		}
		if err := cc.SetBucketRead(r.Context(), externalID, ""); err != nil {
			h.fail(w, err)
			return
		}
		httpx.OK(w, map[string]any{"result": false})
		return
	case "GET_OBJECT_ACL", "UPDATE_OBJECT_ACL", "GENERATE_TEMP_URL":
		// Per-object ACLs and presigned temp URLs are not implemented → 501.
		httpx.Err(w, http.StatusNotImplemented, http.StatusNotImplemented, "object ACL / temp-url is not supported on this object store")
		return
	}

	h.fail(w, httpx.BadRequest(fmt.Sprintf("action %q is not supported", req.Action)))
}

// cloudObjectDownload resolves a download token
// (whitelisted — the token IS the auth, no bearer) → streams the cloud object's bytes (the
// object-store DOWNLOAD action).
func (h *Handler) cloudObjectDownload(w http.ResponseWriter, r *http.Request) {
	if h.downloads == nil {
		h.fail(w, httpx.NotFound("Download not found"))
		return
	}
	tok, err := h.downloads.ByID(r.Context(), chi.URLParam(r, "token"))
	if err != nil {
		h.fail(w, err)
		return
	}
	if tok == nil {
		h.fail(w, httpx.NotFound("Download not found"))
		return
	}
	proj, err := h.svc.GetProjectByID(r.Context(), tok.ProjectID)
	if err != nil || proj == nil {
		h.fail(w, httpx.NotFound("Download not found"))
		return
	}
	cc, ok := h.tryTenantClient(r.Context(), proj, tok.ServiceID)
	if !ok {
		httpx.Err(w, http.StatusServiceUnavailable, http.StatusServiceUnavailable, "cloud client not ready")
		return
	}
	switch tok.Type {
	case cloud.DownloadTypeObject:
		objectName := tok.Metadata["objectName"]
		obj, err := cc.OpenObject(r.Context(), tok.ExternalID, objectName)
		if err != nil {
			h.fail(w, err)
			return
		}
		defer obj.Body.Close()
		streamObject(w, obj, objectName)
	default:
		h.fail(w, httpx.NewError(http.StatusNotImplemented, http.StatusNotImplemented, "download type not supported"))
	}
}

// streamObject copies an object to the client as it is read from the store, never whole into memory: the route is
// reached with a token alone, and an object is as large as its bucket's quota allows.
func streamObject(w http.ResponseWriter, obj *client.ObjectStream, objectName string) {
	fn := objectName
	if i := strings.LastIndex(fn, "/"); i >= 0 {
		fn = fn[i+1:]
	}
	w.Header().Set("Content-Type", obj.ContentType)
	w.Header().Set("Content-Disposition", "attachment; filename="+fn)
	if obj.Size >= 0 {
		w.Header().Set("Content-Length", strconv.FormatInt(obj.Size, 10))
	}
	// An error from here on is a client that went away or a store that stopped: the status is sent, and the short
	// body against the Content-Length tells the client.
	_, _ = io.Copy(w, obj.Body)
}

// consoleWebsocketURL builds the PUBLIC endpoint the browser's noVNC client connects to.
// apiBaseURL is http(s); noVNC requires a ws(s) scheme.
func (h *Handler) consoleWebsocketURL(token string) string {
	base := strings.TrimRight(h.apiBaseURL, "/")
	switch {
	case strings.HasPrefix(base, "https://"):
		base = "wss://" + strings.TrimPrefix(base, "https://")
	case strings.HasPrefix(base, "http://"):
		base = "ws://" + strings.TrimPrefix(base, "http://")
	}
	return base + "/api/v1/console/" + token + "/websockify"
}

// consoleBackend validates a PVE vncwebsocket URL (port + vncticket query, see pve.Console) and
// normalises it to the transport's scheme: ReverseProxy dials http(s) and performs the Upgrade
// itself, so ws(s) maps to http(s). Anything else is refused rather than proxied.
func consoleBackend(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("console: unparseable console url %q", raw)
	}
	scheme := u.Scheme
	switch scheme {
	case "http", "https":
	case "ws":
		scheme = "http"
	case "wss":
		scheme = "https"
	default:
		return nil, fmt.Errorf("console: unsupported console url scheme %q", u.Scheme)
	}
	if u.Query().Get("vncticket") == "" {
		return nil, fmt.Errorf("console: console url carries no vncticket")
	}
	return &url.URL{Scheme: scheme, Host: u.Host, Path: u.Path, RawQuery: u.RawQuery}, nil
}

// cloudConsoleProxy reverse-proxies the console WebSocket to the PVE node. Whitelisted — the
// console token IS the auth (same model as the download route: a bearer header cannot ride on a
// WebSocket handshake). This is what keeps the PVE API OFF the public internet: the browser only
// ever talks to ProxCloud. httputil.ReverseProxy carries the HTTP/1.1
// Upgrade through natively.
func (h *Handler) cloudConsoleProxy(w http.ResponseWriter, r *http.Request) {
	if h.downloads == nil {
		h.fail(w, httpx.NotFound("Console not found"))
		return
	}
	tok, err := h.downloads.ByID(r.Context(), chi.URLParam(r, "token"))
	if err != nil {
		h.fail(w, err)
		return
	}
	// Type check keeps a download token from being replayed as a console token (and vice versa).
	if tok == nil || tok.Type != cloud.DownloadTypeConsole {
		h.fail(w, httpx.NotFound("Console not found"))
		return
	}
	backend, err := consoleBackend(tok.Metadata["consoleUrl"])
	if err != nil {
		slog.Warn("console token carries an unusable console url", "err", err)
		httpx.Err(w, http.StatusBadGateway, http.StatusBadGateway, "console backend unavailable")
		return
	}
	// The PVE console backend needs the provider's API-token header on the upgrade
	// request and (usually) its pinned self-signed TLS — resolved fresh here, never
	// persisted in the token.
	es, eerr := h.esSvc.Get(r.Context(), tok.ServiceID)
	if eerr != nil || es == nil || !es.IsProxmox() {
		httpx.Err(w, http.StatusBadGateway, http.StatusBadGateway, "console backend unavailable")
		return
	}
	cfg := es.PVEConfig()
	backendAuth := pve.AuthHeaderFor(cfg)
	transport := &http.Transport{TLSClientConfig: pve.TLSConfigFor(cfg)}
	proxy := &httputil.ReverseProxy{
		Transport: transport,
		Director: func(req *http.Request) {
			req.URL.Scheme, req.URL.Host = backend.Scheme, backend.Host
			req.URL.Path, req.URL.RawQuery = backend.Path, backend.RawQuery
			req.Host = backend.Host
			// The console token in the URL is the ONLY intended credential. This endpoint shares an
			// origin with the API, so the browser attaches its ProxCloud cookies to the handshake —
			// never forward the caller's session/bearer down to the PVE node.
			for _, h := range []string{"Authorization", "Cookie", "X-Api-Key"} {
				req.Header.Del(h)
			}
			req.Header.Set("Authorization", backendAuth)
			// Present as same-origin so the backend never has to allow-list the ProxCloud hostname.
			req.Header.Set("Origin", backend.Scheme+"://"+backend.Host)
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			slog.Warn("console proxy failed", "err", err)
			httpx.Err(w, http.StatusBadGateway, http.StatusBadGateway, "console backend unavailable")
		},
	}
	if user := tok.Metadata[consoleTermUser]; user != "" {
		// A serial session opens with "<user>:<ticket>\n". The proxy sends it before relaying anything of the
		// browser's, so the platform's PVE user never reaches the tenant.
		open := wsClientFrame([]byte(user + ":" + backend.Query().Get("vncticket") + "\n"))
		proxy.ModifyResponse = func(res *http.Response) error {
			if res.StatusCode != http.StatusSwitchingProtocols {
				return nil
			}
			conn, ok := res.Body.(io.Writer)
			if !ok {
				return errors.New("console: backend connection is not writable")
			}
			_, err := conn.Write(open)
			return err
		}
	}
	proxy.ServeHTTP(w, r)
}

// wsClientFrame is payload as one masked binary WebSocket frame, the way a browser sends it (RFC 6455 §5.2).
func wsClientFrame(payload []byte) []byte {
	b := []byte{0x82}
	switch n := len(payload); {
	case n < 126:
		b = append(b, 0x80|byte(n))
	case n < 1<<16:
		b = append(b, 0x80|126, byte(n>>8), byte(n))
	default:
		b = binary.BigEndian.AppendUint64(append(b, 0x80|127), uint64(n))
	}
	var key [4]byte
	_, _ = rand.Read(key[:])
	b = append(b, key[:]...)
	for i, c := range payload {
		b = append(b, c^key[i%4])
	}
	return b
}

// cloudUploadBucketFile streams the raw request body into a bucket object (?objectName=).
func (h *Handler) cloudUploadBucketFile(w http.ResponseWriter, r *http.Request) {
	u, ok := h.principal(w, r)
	if !ok {
		return
	}
	proj, ok := h.project(w, r, u, rbac.ProjectCloudResourceManage)
	if !ok {
		return
	}
	if err := refuseNewUsage(proj); err != nil {
		h.fail(w, err)
		return
	}
	cr, _ := h.cloud.FindByID(r.Context(), chi.URLParam(r, "resourceId"))
	if cr == nil || cr.ProjectID != proj.ID {
		h.fail(w, httpx.NotFound("Resource not found"))
		return
	}
	objectName := r.URL.Query().Get("objectName")
	if r.ContentLength < 0 {
		h.fail(w, httpx.BadRequest("Content-Length header is required for bucket object uploads"))
		return
	}
	cc, ok := h.tryTenantClient(r.Context(), proj, cr.ServiceID)
	if !ok {
		httpx.Err(w, http.StatusServiceUnavailable, http.StatusServiceUnavailable, "cloud client not ready")
		return
	}
	if err := cc.UploadBucketObject(r.Context(), cr.ExternalID, objectName, r.Header.Get("Content-Type"), r.ContentLength, r.Body); err != nil {
		h.fail(w, err)
		return
	}
	h.refreshBucketCache(r.Context(), cc, cr)
	h.cloudResourceAudit(u, proj, "CLOUD_RESOURCE_ACTION", "UPLOAD_OBJECT", cr)
	w.WriteHeader(http.StatusNoContent)
}

// strAny coerces a free-form JSON value to a string ("" when not a string).
func strAny(v any) string { s, _ := v.(string); return s }

// strMap coerces a free-form JSON object into a map[string]string (stringifying scalar values),
// for the object/bucket metadata maps the FE sends in action data.
func strMap(v any) map[string]string {
	m, ok := v.(map[string]any)
	if !ok {
		return map[string]string{}
	}
	out := make(map[string]string, len(m))
	for k, val := range m {
		out[k] = strAny(val)
	}
	return out
}

// refreshBucketCache re-fetches the bucket's live size/count and persists the updated cache doc
// (a resource sync after a mutating object action). Best-effort, no-op for a nil cr.
func (h *Handler) refreshBucketCache(ctx context.Context, cc *client.Client, cr *cloud.CloudResource) {
	if cr == nil {
		return
	}
	b, err := cc.GetBucket(ctx, cr.ExternalID)
	if err != nil || b == nil {
		return
	}
	h.storeBucket(ctx, cr, b)
}

// storeBucket writes the bucket as read just now over its row as it is now, and not over the one the caller read: an
// upload can last long, and a sync or another request may have recorded a size since.
func (h *Handler) storeBucket(ctx context.Context, cr *cloud.CloudResource, fresh map[string]any) {
	cr.Data = fresh
	if saved, err := h.cloud.Upsert(ctx, cr, client.KeepLastUsage); err == nil {
		*cr = *saved
	}
}

// bucketResult returns the cached resource for an action that yields the updated resource;
// empty object when the bucket isn't cached.
func bucketResult(cr *cloud.CloudResource) any {
	if cr == nil {
		return map[string]any{}
	}
	return *cr
}

// intAny coerces a free-form JSON number/string to an int (0 when not numeric).
func intAny(v any) int {
	switch n := v.(type) {
	case float64:
		return int(n)
	case int:
		return n
	case int64:
		return int(n)
	case json.Number:
		i, _ := n.Int64()
		return int(i)
	}
	return 0
}

// strSlice coerces a free-form JSON array to a []string (nil when not an array of strings).
func strSlice(v any) []string {
	arr, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(arr))
	for _, e := range arr {
		if s, ok := e.(string); ok {
			out = append(out, s)
		}
	}
	return out
}
