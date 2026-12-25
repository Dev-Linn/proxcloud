package project

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"

	"github.com/mutex-solutions/proxcloud/internal/cloud"
	"github.com/mutex-solutions/proxcloud/internal/cloud/cephcred"
	"github.com/mutex-solutions/proxcloud/internal/cloud/dbaas"
	"github.com/mutex-solutions/proxcloud/internal/cloud/dbaascred"
	"github.com/mutex-solutions/proxcloud/internal/cloud/dnsnames"
	"github.com/mutex-solutions/proxcloud/internal/cloud/function"
	"github.com/mutex-solutions/proxcloud/internal/cloud/kamaji"
	"github.com/mutex-solutions/proxcloud/internal/cloud/lbgw"
	"github.com/mutex-solutions/proxcloud/internal/cloud/pve"
	"github.com/mutex-solutions/proxcloud/internal/cloud/sandbox"
	"github.com/mutex-solutions/proxcloud/internal/durablejobs"
	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/audit"
	"github.com/mutex-solutions/proxcloud/internal/platform/billing"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
	"github.com/mutex-solutions/proxcloud/internal/platform/lock"
	"github.com/mutex-solutions/proxcloud/internal/platform/org"
	"github.com/mutex-solutions/proxcloud/internal/platform/pricing"
	"github.com/mutex-solutions/proxcloud/internal/platform/pveflavor"
	"github.com/mutex-solutions/proxcloud/internal/platform/rbac"
	"github.com/mutex-solutions/proxcloud/internal/platform/user"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
	"github.com/mutex-solutions/proxcloud/pkg/textcrypt"
)

type Handler struct {
	svc     *Service
	policy  *Policy
	orgSvc  *org.Service
	users   *user.Repo
	audit   *audit.Service
	billing *billing.Repo
	cloud   *cloud.Repo
	esSvc   *externalservice.Service
	// pricing + engine back the client price-preview (/pricing/{projectId}/service/{esId}[/types]):
	// rate a BillingResource against the project's price plans.
	pricing *pricing.Repo
	engine  *pricing.Engine
	// forecaster projects the cost-info month-end forecast (SetForecaster; nil = forecast stays the
	// current cost, flagged approximate).
	forecaster billing.Forecaster
	// billingMover wraps a move to another paying profile (billing_move.go; nil = the write alone).
	billingMover BillingMover
	// orgMover wraps an operator's change of the profile an organization pays with (billing_move.go; nil = the write alone).
	orgMover OrganizationMover
	// metadata reads the admin-configured instanceMetadataOption collection for the create-form
	// metadata panel.
	metadata *InstanceMetadataReader
	// defaultRegion is the region assumed when a project binding names none
	// (cfg.DefaultRegion).
	defaultRegion string
	// downloads mints/resolves short-lived cloud-object download tokens (object-store DOWNLOAD →
	// GET /download/{token}); apiBaseURL builds the token URL. Set via SetDownloads (nil-safe).
	downloads  *cloud.DownloadRepo
	apiBaseURL string
	consoleURL string
	// customMenu feeds admin Custom Menu items into the /init menu (nil-safe;
	// merged into the menu build). Set via SetCustomMenu.
	customMenu *CustomMenuReader
	// cephCreds stores/reads per-project Ceph RGW (S3) credentials — required to build a project-keyed
	// ceph client for bucket + object I/O, and written by the ceph bootstrap. Set via SetCephCreds
	// (nil = ceph-s3 provisioning + writes are unavailable).
	cephCreds *cephcred.Repo
	// cephKeys stores the project's EXTRA S3 access keys (each is its own RGW user, granted onto buckets
	// via bucket policy). Set via SetCephCreds (nil = the S3-key surface is unavailable).
	cephKeys *cephcred.KeyRepo
	// dbaasCreds stores the per-project limited backup-user credentials on the platform's internal object store;
	// teardown removes the store user and its row. Set via SetDbaasCreds (nil = teardown leaves them).
	dbaasCreds *dbaascred.Repo
	// kamajiFor builds the Managed-Kubernetes service for a kamaji provider (management-cluster
	// client from the provider's kubeconfig). Set via SetKamaji (nil = kamaji provisioning +
	// cluster writes are unavailable).
	kamajiFor func(es *externalservice.ExternalService) (*kamaji.Service, error)
	// kamajiReleaseJobs queues a deleted cluster's release (cloud_kamaji_release.go). nil: the sync's sweep alone.
	kamajiReleaseJobs interface {
		Enqueue(ctx context.Context, kind, key string, payload []byte, maxAttempts int) (string, error)
	}
	// dbaasFor builds the Managed-Database service for a dbaas provider (DB-cluster client from
	// the provider's kubeconfig). Set via SetDbaas (nil = dbaas provisioning + database writes
	// are unavailable).
	dbaasFor func(es *externalservice.ExternalService) (*dbaas.Service, error)
	// pveFor builds the Proxmox VE service for a proxmox provider (admin-token client).
	// Set via SetProxmox (nil = proxmox provisioning + VM writes are unavailable).
	pveFor func(es *externalservice.ExternalService) (*pve.Service, error)
	// pveFlavors is the Proxmox flavor catalog (SetPVEFlavors; nil = proxmox SERVER
	// creates are unavailable).
	pveFlavors *pveflavor.Repo
	// sdnLock serializes PVE SDN applies platform-wide (SetSDNLock; nil = proxmox
	// network writes are unavailable).
	sdnLock *lock.ShedLock
	// publicIPs allocates Proxmox public-NIC addresses (SetPublicIPs; nil = public
	// NICs cannot attach).
	publicIPs *PublicIPRepo
	// idempotency remembers creates that carried an Idempotency-Key (SetIdempotency; nil = the header is ignored);
	// idempotencyMAC keys the HMAC of their bodies.
	idempotency    *pgdoc.Store
	idempotencyMAC []byte
	// pveReservations holds what building Proxmox servers take of their project's quota (SetPVEReservations).
	pveReservations *PVEReservationRepo
	// serverJobs and serverBuilds run Proxmox server creates as durable jobs (SetServerJobs, cloud_server_job_pve.go).
	// nil: a create builds its server inside the request.
	serverJobs   *durablejobs.Store
	serverBuilds *pgdoc.Store
	// powerJobs follows accepted Proxmox power tasks (SetServerPowerJobs, cloud_server_power_job.go). nil: the request
	// waits for the task.
	powerJobs powerJobs
	// seeds holds Proxmox server seeds (SetSeeds; nil = user-data is refused).
	seeds *SeedRepo
	// csiGW gives new Kubernetes clusters block volumes through the CSI gateway (SetCSIGateway; nil = none, except
	// on sharedWorkers).
	csiGW *CSIGateway
	// lbGW holds the credentials and states of the clusters' load balancers (SetLBGateway; nil = no cluster balancer).
	lbGW *lbgw.Store
	// lbPasses is the last finished pass over each cluster's balancer (cluster id -> lbPass), by which a controller's
	// PUT that changes nothing starts no pass of its own (lbPassDue).
	lbPasses sync.Map
	// lbChanged marks the clusters a converge was asked for while another one held the cluster's lock
	// (lbClusterConverge).
	lbChanged sync.Map
	// lbRetries holds the balancers whose apply the platform is trying again by itself (lbRetry), by key, and under
	// "certs-" the last delivery of certificates to each (lbCertDeliver).
	lbRetries sync.Map
	// sandboxFor builds the sandbox service for a sandbox provider (sandbox-cluster client from
	// the provider's kubeconfig). SetSandbox; nil = sandbox provisioning and writes are off.
	sandboxFor func(es *externalservice.ExternalService) (*sandbox.Service, error)
	// sandboxGates checks a sandbox provider's release gates (SetSandboxGates; nil = every sandbox
	// usage is refused). gateCache holds the last verdict per provider (sandboxReleaseGate).
	sandboxGates func(ctx context.Context, es *externalservice.ExternalService) []sandbox.Gate
	gateMu       sync.Mutex
	gateCache    map[string]gateVerdict
	// functionFor builds the function service for a sandbox provider; fns, fnDeps and fnHosts are the functions,
	// function_deployments and function_hosts (every host ever issued) collections (cloud_function.go); fnKeys seals
	// function secrets and registry passwords at rest (nil = no write of one is taken). SetFunctions; unset = every
	// function route answers 503.
	functionFor          func(es *externalservice.ExternalService) (*function.Service, error)
	fns, fnDeps, fnHosts *pgdoc.Store
	fnKeys               *textcrypt.BlobKeys
	// fnScheduler: the job scheduler runs (SetFunctionScheduler; false = no function usage starts). fnBillingExternal:
	// billing is the external provider (SetFunctionBillingExternal; true = functions are offered nowhere). fnTokens are
	// the providers' function wake tokens as last read (functionTokenServices). fnEgress is when each provider's
	// cluster last refused a function's egress policy with 403 (egressMayWrite).
	fnScheduler       bool
	fnBillingExternal bool
	fnTokens          fnTokens
	fnEgress          fnEgress
	// fnClock is the clock the reaper, the deploy sync, the proxy's activity route, the instance count's writer and
	// the deletes decide on (fnNow): nil = the wall clock. Tests set it to run the jobs on a timeline of their own.
	fnClock func() time.Time
	// lbCerts holds the projects' TLS certificates, each sealed with lbCertKeys (SetLBCertificates; nil = no
	// certificate is taken, and no tls or https listener is served).
	lbCerts    *pgdoc.Store
	lbCertKeys *textcrypt.BlobKeys
	// sbKeys holds the sandbox API keys, SHA-256 only (SetSandboxKeys; nil = the E2B API refuses every key).
	sbKeys *pgdoc.Store
	// regTokens holds the container registry's tokens, SHA-256 only (SetRegistryTokens; nil = the token service refuses
	// every login).
	regTokens *pgdoc.Store
	regImages registryImages
	regHTTP   *http.Client // SetRegistryHTTPForTest; nil outside tests
	// sbTemplates holds the projects' custom templates and their builds (SetSandboxTemplates; nil = off).
	sbTemplates   *pgdoc.Store
	sbBuildPinsDB *pgdoc.DB
	sbRuntimeDB   *pgdoc.DB // standalone CREATE owner and runtime pins on PRIMARY
	// sbPaused holds the paused sandboxes (SetSandboxPaused; nil = pause and resume off).
	sbPaused   *pgdoc.Store
	sbSafety   *pgdoc.Store
	sbNotifier sandboxNotifier
	// dnsOwnership holds short-lived, nonexclusive TXT proofs for new zones only.
	dnsOwnership *pgdoc.Store
	// dnsCreds keeps the projects' DNS tokens (SetDNSCredentials; nil = none is taken, 503).
	dnsCreds *dnsnames.Credentials
	// inviteCleanup deletes a project's invitations and cancels their queued mail (SetInviteCleanup; nil = teardown leaves
	// them).
	inviteCleanup func(ctx context.Context, projectID string) error
	// afterBind runs right after a binding is stored (SetAfterBindForTest; nil outside tests).
	afterBind func(ctx context.Context, projectID string) error
}

// SetInviteCleanup wires the invitations leg of the teardown (projectinvite.Repo.DeleteForProject; that package imports
// this one).
func (h *Handler) SetInviteCleanup(f func(ctx context.Context, projectID string) error) {
	h.inviteCleanup = f
}

// SetSandbox wires the sandbox service factory (enables sandbox provisioning and the SANDBOX
// write surface for sandbox providers).
func (h *Handler) SetSandbox(f func(es *externalservice.ExternalService) (*sandbox.Service, error)) {
	h.sandboxFor = f
}

// SetSandboxGates wires the release-gate check every sandbox create, exec and timeout extension passes.
func (h *Handler) SetSandboxGates(f func(ctx context.Context, es *externalservice.ExternalService) []sandbox.Gate) {
	h.sandboxGates = f
}

// SetCustomMenu wires the customMenuItem reader into the /init menu build.
func (h *Handler) SetCustomMenu(r *CustomMenuReader) { h.customMenu = r }

// SetCephCreds wires the ceph credential + S3-key stores (enables ceph-s3 provisioning, bucket writes and
// the per-project S3 access keys).
func (h *Handler) SetCephCreds(r *cephcred.Repo, keys *cephcred.KeyRepo) {
	h.cephCreds, h.cephKeys = r, keys
}

// SetKamaji wires the kamaji Managed-Kubernetes service factory (enables kamaji provisioning and
// the KUBERNETES_CLUSTER write surface for kamaji providers).
func (h *Handler) SetKamaji(f func(es *externalservice.ExternalService) (*kamaji.Service, error)) {
	h.kamajiFor = f
}

// SetDbaas wires the dbaas Managed-Database service factory (enables dbaas provisioning and the
// DATABASE_CLUSTER write surface for dbaas providers).
func (h *Handler) SetDbaas(f func(es *externalservice.ExternalService) (*dbaas.Service, error)) {
	h.dbaasFor = f
}

// SetDbaasCreds wires the per-project database-backup credential store (enables teardown to remove the project's
// limited backup user on the internal object store and its row).
func (h *Handler) SetDbaasCreds(r *dbaascred.Repo) {
	h.dbaasCreds = r
}

// SetProxmox wires the Proxmox VE service factory (enables proxmox provisioning and the
// SERVER/VOLUME/IMAGE write surface for proxmox providers).
func (h *Handler) SetProxmox(f func(es *externalservice.ExternalService) (*pve.Service, error)) {
	h.pveFor = f
}

// SetDownloads wires the cloud-download token repo + the api base URL for the object DOWNLOAD action.
func (h *Handler) SetDownloads(d *cloud.DownloadRepo, apiBaseURL string) {
	h.downloads, h.apiBaseURL = d, apiBaseURL
}

func NewHandler(svc *Service, policy *Policy, orgSvc *org.Service, users *user.Repo, a *audit.Service, billingRepo *billing.Repo, cloudRepo *cloud.Repo, esSvc *externalservice.Service, pricingRepo *pricing.Repo, metadata *InstanceMetadataReader, defaultRegion string) *Handler {
	return &Handler{svc: svc, policy: policy, orgSvc: orgSvc, users: users, audit: a, billing: billingRepo, cloud: cloudRepo, esSvc: esSvc, pricing: pricingRepo, engine: pricing.NewEngine(nil), metadata: metadata, defaultRegion: defaultRegion}
}

// projectAudit emits a PROJECT event from a client (clientUser) action.
func (h *Handler) projectAudit(u *user.User, p *Project, action string) {
	ev := audit.ClientUserEvent(u.Sub, u.FullName())
	ev.EventContext = audit.ContextProject
	ev.Action = action
	ev.ResourceType = audit.ResourceProject
	ev.ResourceID = p.ID
	ev.ResourceDisplayName = p.Name
	ev.OrganizationID = p.OrganizationID
	ev.ProjectID = p.ID
	ev.Outcome = audit.OutcomeSuccess
	h.audit.LogAsync(ev)
}

// cloudResourceAudit emits a client cloud-resource event that carries the RESOURCE's own
// identity (kind, id, name) rather than only the project's — so the event is findable by
// searching for the bucket/server/etc. The coarse action (CLOUD_RESOURCE_CREATE/DELETE/ACTION)
// stays for backward-compatible filtering; the specific verb (e.g. MAKE_BUCKET_PUBLIC, REBOOT)
// goes in resourceMetadata. project/org ids still scope the event for the org-audit reader.
// A nil cr degrades to a project-scoped event (never drops the audit).
func (h *Handler) cloudResourceAudit(u *user.User, p *Project, action, verb string, cr *cloud.CloudResource) {
	if cr == nil {
		h.projectAudit(u, p, action)
		return
	}
	h.audit.LogAsync(newCloudResourceEvent(u, p, action, verb, cr))
}

// unauditedActions change nothing and hand out no credential. GET_KUBECONFIG and GET_CONNECTION_INFO are reads too, but
// who took a credential is what an audit trail is for.
var unauditedActions = map[string]bool{"GET_SETTINGS": true, "GET_POLICY": true, "GET_LOGS": true, "LIST_BACKUPS": true, "REFRESH": true}

// runAudited runs a provider's action handler and logs once it handled the action and succeeded, so a handler with many
// actions needs no audit call on each success path. The event never carries the action's data: much of it is secret.
func runAudited(w http.ResponseWriter, protoMajor int, action string, handle func(http.ResponseWriter) bool, log func()) bool {
	ww := middleware.NewWrapResponseWriter(w, protoMajor)
	handled := handle(ww)
	if handled && ww.Status()/100 == 2 && !unauditedActions[action] {
		log()
	}
	return handled
}

// newCloudResourceEvent builds the cloud-resource audit event (pure — no I/O, unit-testable).
func newCloudResourceEvent(u *user.User, p *Project, action, verb string, cr *cloud.CloudResource) audit.AuditEvent {
	ev := audit.ClientUserEvent(u.Sub, u.FullName())
	ev.EventContext = audit.ContextProject
	ev.Action = action
	ev.ResourceType = cloudAuditKind(cr.Type)
	ev.ResourceID = cloudAuditID(cr)
	ev.ResourceDisplayName = cloudResourceName(cr)
	ev.OrganizationID = p.OrganizationID
	ev.ProjectID = p.ID
	meta := map[string]any{"projectName": p.Name, "resourceType": cr.Type, "cacheId": cr.ID}
	if cr.ExternalID != "" {
		meta["externalId"] = cr.ExternalID
	}
	if verb != "" && verb != action {
		meta["verb"] = verb
	}
	ev.ResourceMetadata = meta
	ev.Outcome = audit.OutcomeSuccess
	return ev
}

// cloudAuditKind maps a cloud resource type to an audit resourceType, defaulting to a generic
// CLOUD_RESOURCE for types with no dedicated audit constant.
func cloudAuditKind(t string) string {
	if t == "" {
		return "CLOUD_RESOURCE"
	}
	return t
}

// cloudAuditID prefers the provider-side external id (PVE vmid / RGW name — what an operator sees in the cloud) and
// falls back to the proxcloud cache id.
func cloudAuditID(cr *cloud.CloudResource) string {
	if cr.ExternalID != "" {
		return cr.ExternalID
	}
	return cr.ID
}

// cloudResourceName is the human name of a cloud resource for the audit display column:
// bucketName for buckets, else name/displayName from Data, else the external id.
func cloudResourceName(cr *cloud.CloudResource) string {
	for _, k := range []string{"bucketName", "name", "displayName"} {
		if s, ok := cr.Data[k].(string); ok && s != "" {
			return s
		}
	}
	if cr.ExternalID != "" {
		return cr.ExternalID
	}
	return cr.ID
}

// Routes registers the project endpoints under the /api/v1 group (the platform
// subset; cloud/billing-usage endpoints are deferred).
func (h *Handler) Routes(r chi.Router) {
	r.Post("/internal/sandboxes/{sandboxID}/wake", h.sandboxWake) // sandbox-proxy, its own bearer (public in pkg/auth)
	// sandbox-proxy's function calls, with the provider's function wake token (public in pkg/auth). The activity
	// route is registered first: "activity" is no function id.
	r.Post("/internal/functions/activity", h.functionActivity)
	r.Post("/internal/functions/{functionID}/wake", h.functionWake)
	r.Get("/internal/registry/token", h.registryPass) // the container registry's token service: the Basic login is the auth
	r.Get("/project", h.list)
	r.Post("/project", h.create)
	r.Get("/project/{id}", h.get)
	r.Delete("/project/{id}", h.scheduleDeletion)
	r.Delete("/project/{id}/now", h.deleteNow)
	r.Delete("/project/{id}/cancel", h.cancelDeletion)
	r.Post("/project/{id}/rename", h.rename)
	r.Put("/project/{id}/organization", h.updateOrganization)
	r.Get("/project/{id}/members", h.getMembers)
	r.Post("/project/{id}/members", h.addUserToProject)
	r.Put("/project/{id}/members/{sub}/role", h.updateProjectMemberRole)
	r.Delete("/project/{id}/members", h.removeUserFromProject)
	r.Get("/project/{id}/billing", h.billingSummary)
	// POST /{id}/billing/{billingProfileId} → swap the project's billing profile
	// (validity-gated on both profiles).
	r.Post("/project/{id}/billing/{billingProfileId}", h.changeBillingProfile)
	r.Get("/project/{id}/resources/counts", h.resourceCounts)
	r.Get("/project/{id}/resource/count", h.resourceStats)
	r.Get("/project/{id}/quota-usage", h.quotaUsage)
	r.Get("/project/{id}/gpu-capacity", h.projectGPUCapacity)
	r.Get("/project/{id}/resource-types", h.resourceTypes)
	// TLS certificates of the project's load balancers (cloud_lb_certs.go).
	r.Get("/project/{id}/certificates", h.lbCertList)
	r.Post("/project/{id}/certificates", h.lbCertCreate)
	r.Get("/project/{id}/certificates/{certId}", h.lbCertGet)
	r.Put("/project/{id}/certificates/{certId}", h.lbCertReplace)
	r.Delete("/project/{id}/certificates/{certId}", h.lbCertDelete)
	// Serverless functions (cloud_function.go, cloud_function_public.go). Nothing else of them is registered: no
	// hostnames, no builds, no repository links.
	r.Get("/project/{id}/functions", h.functionList)
	r.Post("/project/{id}/functions", h.functionCreate)
	r.Get("/project/{id}/functions/{fn}", h.functionGet)
	r.Patch("/project/{id}/functions/{fn}", h.functionUpdate)
	r.Delete("/project/{id}/functions/{fn}", h.functionDelete)
	r.Get("/project/{id}/functions/{fn}/deployments", h.functionDeployments)
	r.Post("/project/{id}/functions/{fn}/rollback", h.functionRollback)
	r.Post("/project/{id}/functions/{fn}/action", h.functionAction)
	r.Get("/project/{id}/functions/{fn}/logs", h.functionLogs)
	r.Post("/project/{id}/functions/{fn}/token", h.functionToken)
	// Sandbox API keys: the E2B_API_KEY of the E2B-compatible API (e2b_keys.go).
	r.Get("/project/{id}/sandbox-paused", h.nativePausedList)
	r.Post("/project/{id}/sandbox-paused/{sandboxID}/resume", h.nativePausedResume)
	r.Delete("/project/{id}/sandbox-paused/{sandboxID}", h.nativePausedDelete)
	r.Get("/project/{id}/sandbox-api-keys", h.sandboxKeyList)
	r.Post("/project/{id}/sandbox-api-keys", h.sandboxKeyCreate)
	r.Delete("/project/{id}/sandbox-api-keys/{keyId}", h.sandboxKeyDelete)
	// Tokens of the project's container registry (registry_tokens.go).
	r.Get("/project/{id}/registry/tokens", h.registryTokenList)
	r.Post("/project/{id}/registry/tokens", h.registryTokenCreate)
	r.Delete("/project/{id}/registry/tokens/{tokenId}", h.registryTokenDelete)
	r.Post("/project/{id}/registry/cluster-access", h.registryClusterAccess) // registry_cluster.go
	// The registry itself: what is stored there, and the delete of a tag (registry.go).
	r.Get("/project/{id}/registry", h.registryGet)
	r.Get("/project/{id}/registry/repositories", h.registryRepositories)
	r.Get("/project/{id}/registry/tags", h.registryTags)
	r.Delete("/project/{id}/registry/tags", h.registryTagDelete)
	r.Get("/project/{id}/sandbox-templates", h.consoleTemplateList)
	r.Get("/project/{id}/sandbox-templates/capabilities", h.consoleTemplateCapabilities)
	r.Post("/project/{id}/sandbox-templates/import", h.consoleTemplateImport)
	r.Post("/project/{id}/sandbox-templates/{templateId}/aliases", h.consoleTemplateAliases)
	r.Delete("/project/{id}/sandbox-templates/{templateId}/aliases", h.consoleTemplateAliases)
	r.Get("/project/{id}/sandbox-templates/{templateId}/prepare", h.consoleTemplatePrepare)
	r.Post("/project/{id}/sandbox-templates/{templateId}/prepare", h.consoleTemplatePrepare)
	r.Post("/project/{id}/sandbox-templates/{templateId}/builds", h.consoleTemplateBuild)
	r.Get("/project/{id}/sandbox-templates/{templateId}/builds/{buildId}/logs", h.consoleTemplateLogs)
	r.Delete("/project/{id}/sandbox-templates/{templateId}", h.consoleTemplateDelete)
	// GET /{id}/public-networks → the provider's router:external networks filtered by the
	// project's publicNetworkIds allow-list — see publicnetworks.go.
	r.Get("/project/{id}/public-networks", h.publicNetworks)
	r.Get("/project/{id}/instance-metadata-options", h.instanceMetadataOptions)
	// Price-preview (create forms) — empty when billingResources is empty (the
	// wizard sends []) or the rating preview is deferred; 200-empty, not 404, so the FE renders.
	r.Post("/pricing/{projectId}/service/{externalServiceId}", h.pricingSingle)
	r.Post("/pricing/{projectId}/service/{externalServiceId}/types", h.pricingTypes)
	// Client cloud read/glue surface (dashboard bootstrap) — see clientcloud.go.
	r.Get("/init/{projectId}", h.initUI)
	r.Get("/search/{projectId}", h.search)
	r.Get("/project/{projectId}/service", h.projectServices)
	// Service get (by service id). chi: the position-3 param reuses the sibling
	// {serviceType} node name; the handler reads it as the service id.
	r.Get("/project/{projectId}/service/{serviceType}", h.projectServiceByID)
	r.Get("/project/{projectId}/service/{serviceType}/location", h.projectLocations)
	r.Get("/project/{id}/cost-info", h.projectCostInfo)
	r.Post("/project/{id}/init", h.projectInit)
	// POST /{id}/resource?type= → cached resources filtered by type.
	r.Post("/project/{id}/resource", h.cloudResourceList)
	// GET /{projectId}/cloud/{id} → one cached resource; a server, a bucket, a Kubernetes cluster and a database are
	// refreshed from their provider first (cloudGet).
	r.Get("/project/{id}/cloud/{resourceId}", h.cloudGet)
	// cloud writes (project:cloud_resource:manage gated; INTERNAL network only).
	r.Post("/project/{id}/cloud", h.cloudCreate)
	// New DNS zones need project/provider/domain-scoped proof BEFORE creation.
	r.Post("/project/{id}/dns-ownership", h.dnsOwnershipChallenge)
	r.Get("/project/{id}/dns-ownership/{ownershipId}", h.dnsOwnershipStatus)
	r.Post("/project/{id}/dns-ownership/{ownershipId}/verify", h.dnsOwnershipVerify)
	r.Delete("/project/{id}/dns-ownership/{ownershipId}", h.dnsOwnershipCancel)
	// DNS tokens of the project (cloud_dns_credentials.go).
	dnsnames.Routes(r, "/project/{id}", h.dnsCredentialGate)
	r.Delete("/project/{id}/cloud/{resourceId}", h.cloudDelete)
	r.Post("/project/{id}/cloud/{resourceId}/action", h.cloudAction)
	// POST /{id}/cloud/{resourceId}/upload-bucket-file
	// ?objectName= with the raw file body → stream into the bucket (204).
	r.Post("/project/{id}/cloud/{resourceId}/upload-bucket-file", h.cloudUploadBucketFile)
	// Download: GET /download/{token} streams a cloud object (whitelisted; token=auth).
	r.Get("/download/{token}", h.cloudObjectDownload)
	// NoCloud seed of a server (whitelisted; the per-VM token is the auth).
	r.Get("/nocloud/{token}/{file}", h.nocloudFile)
	// Console: GET /console/{token}/websockify reverse-proxies the console WebSocket to the
	// PVE node (whitelisted; token=auth — a bearer can't ride a WS handshake).
	// Keeps the PVE API off the public internet.
	r.Get("/console/{token}/websockify", h.cloudConsoleProxy)
	// Collection-level action: catalog actions for the create wizard
	// (PUBLIC_IMAGES, flavor catalog) — must precede no static segment so it doesn't
	// collide with /{resourceId}/action (chi: static "action" wins over the {resourceId} param).
	r.Post("/project/{id}/cloud/action", h.cloudBulkAction)
	// ceph-s3 per-project S3 access keys ("IAM keys"): the project's own credentials, plus extra keys
	// that can be granted onto individual buckets. These return/rotate live secrets, so each handler gates
	// on project:cloud_resource:api_access (NOT :manage) — see cloud_bucket_settings.go.
	r.Get("/project/{id}/s3-credentials", h.s3Credentials)
	r.Post("/project/{id}/s3-credentials/rotate", h.s3CredentialsRotate)
	r.Get("/project/{id}/s3-keys", h.s3KeyList)
	r.Post("/project/{id}/s3-keys", h.s3KeyCreate)
	r.Post("/project/{id}/s3-keys/{keyId}/rotate", h.s3KeyRotate)
	r.Delete("/project/{id}/s3-keys/{keyId}", h.s3KeyDelete)
}

// billingSummary returns the project's billing-profile summary. Project-membership-gated via
// GetProject; the profile id is the project's own (if set) else the owning org's.
func (h *Handler) billingSummary(w http.ResponseWriter, r *http.Request) {
	u, err := h.users.Require(r.Context(), httpx.RC(r.Context()).Sub)
	if err != nil {
		h.fail(w, err)
		return
	}
	p, err := h.svc.GetProject(r.Context(), u.Sub, chi.URLParam(r, "id"))
	if err != nil {
		h.fail(w, err)
		return
	}
	bpID := p.BillingProfileID
	if bpID == "" {
		o, err := h.orgSvc.FindOrganization(r.Context(), p.OrganizationID)
		if err != nil {
			h.fail(w, err)
			return
		}
		if o == nil {
			h.fail(w, httpx.NotFound("Organization not found"))
			return
		}
		bpID = o.BillingProfileID
	}
	bp, err := h.billing.FindByID(r.Context(), bpID)
	if err != nil {
		h.fail(w, err)
		return
	}
	if bp == nil {
		h.fail(w, httpx.NotFound("Billing profile not found"))
		return
	}
	httpx.OK(w, billing.ToSummary(bp).WithFinancials(r.Context(), h.billing, time.Now().UTC()))
}

// changeBillingProfile handles POST /{id}/billing/{bpId}: PROJECT_UPDATE gate, then BOTH profiles
// must be valid for changing (negative balance or SUSPENDED → 400). The current profile is the
// project's own billingProfileId by-id 404 (no org fallback); the target resolves through the
// getBillingProfile(sub,id) read gate (bp 404 → org 404 → BILLING_PROFILE_READ 403). Then the
// project status is synced (NEW → DISABLED) + the billingProfileId swap.
// A move to a profile that cannot pay disables the project, and is refused while it holds anything billable (holdForProfile), so
// there is nothing to suspend here. A project on its way out is refused (409).
func (h *Handler) changeBillingProfile(w http.ResponseWriter, r *http.Request) {
	u, ok := h.principal(w, r)
	if !ok {
		return
	}
	proj, ok := h.project(w, r, u, rbac.ProjectUpdate)
	if !ok {
		return
	}
	if err := CheckTransition(ActionChangeBilling, proj.Status); err != nil {
		h.fail(w, err)
		return
	}
	now := time.Now().UTC()
	bal := billing.NewBalanceService(h.billing)
	// Current profile = the project's own, else the owning org's (the raw-field read 404s/500s
	// on the blank field greenfield projects carry, so the effective-profile fallback is used).
	curID := proj.BillingProfileID
	if curID == "" {
		if o, err := h.orgSvc.FindOrganization(r.Context(), proj.OrganizationID); err == nil && o != nil {
			curID = o.BillingProfileID
		}
	}
	cur, err := h.billing.FindByID(r.Context(), curID)
	if err != nil {
		h.fail(w, err)
		return
	}
	if cur == nil {
		h.fail(w, httpx.NotFound(fmt.Sprintf("Billing profile with id %s not found. ", curID)))
		return
	}
	if err := profileValidForChanging(r.Context(), bal, cur, now); err != nil {
		h.fail(w, err)
		return
	}
	// Target profile through the getBillingProfile(sub,id) gate.
	bpID := chi.URLParam(r, "billingProfileId")
	target, err := h.billing.FindByID(r.Context(), bpID)
	if err != nil {
		h.fail(w, err)
		return
	}
	if target == nil {
		h.fail(w, httpx.NotFound(fmt.Sprintf("Billing profile with id %s not found. ", bpID)))
		return
	}
	// The target profile must belong to the project's OWN organization — a profile from any other
	// org must never be attachable (cross-org billing hijack, even with read on that other org).
	if !sameOrgBillingProfile(target, proj) {
		h.fail(w, httpx.Forbidden("The billing profile does not belong to this project's organization"))
		return
	}
	o, err := h.orgSvc.FindOrganization(r.Context(), target.OrganizationID)
	if err != nil {
		h.fail(w, err)
		return
	}
	if o == nil {
		h.fail(w, httpx.NotFound("Billing Profile has no organization associated"))
		return
	}
	// Attaching a profile mutates the project's billing — gate on the stronger update permission,
	// not the read gate.
	if err := h.policy.RequireOrgPermission(r.Context(), u.Sub, o.ID, rbac.BillingProfileUpdate); err != nil {
		h.fail(w, err)
		return
	}
	if err := profileValidForChanging(r.Context(), bal, target, now); err != nil {
		h.fail(w, err)
		return
	}
	// Nothing here enables a project: this is a member's action. A DISABLED one comes up when its profile activates, or on the
	// next open once it is on a profile that pays.
	expect := proj.Status
	if err := h.holdForProfile(r.Context(), proj, target); err != nil {
		h.fail(w, err)
		return
	}
	proj.BillingProfileID = target.ID
	if err := h.moveBilling(r.Context(), proj.ID, func(ctx context.Context) error {
		return h.svc.ChangeBillingProfile(ctx, proj, expect)
	}); err != nil {
		h.fail(w, err)
		return
	}
	answerProject(w, proj)
}

// holdForProfile disables the project when what it is moving to cannot pay: a profile not active yet, or none at all (nil).
// Metering and rating cover only ENABLED projects, so what it holds there would go unbilled. Pausing it from here would be a
// tenant's own billing change freezing its workloads, and activation has no leg to resume them, so the move is refused until
// nothing billable is left. With billing unconfigured profiles stay NEW for good and nothing is rated anywhere: nothing to hold.
func (h *Handler) holdForProfile(ctx context.Context, proj *Project, target *billing.BillingProfile) error {
	if target != nil && target.Status != billing.StatusNew && target.Status != billing.StatusSuspended {
		return nil
	}
	_, _, configured, err := h.billing.Configuration(ctx)
	if err != nil {
		return err
	}
	if !configured {
		return nil
	}
	what, err := h.billableResource(ctx, proj)
	if err != nil {
		return err
	}
	if what != "" {
		why, fix := "This billing profile is not active yet", "activate the profile"
		if target == nil {
			why, fix = "That organization has no billing profile", "add one"
		}
		return httpx.NewError(http.StatusConflict, http.StatusConflict,
			why+", and "+what+" in this project would go unbilled. Delete it first, or "+fix)
	}
	proj.Status = StatusDisabled
	return nil
}

// billableRows is every row type the charge job rates (the billing registry in cmd/api), with the words the refusal uses. Storage
// counts as much as what runs: S3 keys already issued keep working against the store while the project sits DISABLED.
var billableRows = []struct{ rowType, what string }{
	{cloud.TypeKubernetesCluster, "a Kubernetes cluster"},
	{cloud.TypeDatabaseCluster, "a managed database"},
	{cloud.TypeServer, "a server"},
	{cloud.TypeVolume, "a volume"},
	{cloud.TypeBucket, "a bucket"},
	{cloud.TypeShare, "a file share"},
	{cloud.TypeFloatingIP, "a public IP"},
	{cloud.TypeImage, "an image"},
	{cloud.TypeRegistry, "images in the container registry"},
}

// billableResource names one thing the project holds that billing would rate, "" when there is none. Live for VMs as well as
// from rows: a row can lag a start, and not knowing refuses the change. A provider that has been removed has nothing left to ask:
// the rows above still count what it left. A provider that is there and does not answer is not knowing.
func (h *Handler) billableResource(ctx context.Context, proj *Project) (string, error) {
	for _, b := range billableRows {
		rows, err := h.cloud.FindByProjectAndType(ctx, proj.ID, b.rowType)
		if err != nil {
			return "", err
		}
		// A project that emptied its registry keeps the row, which bills nothing for the time since.
		if slices.ContainsFunc(rows, func(r cloud.CloudResource) bool { return r.Type != cloud.TypeRegistry || registryUsedBytes(&r) > 0 }) {
			return b.what, nil
		}
	}
	if h.pveFor == nil {
		return "", nil
	}
	for _, id := range proj.ServiceIDs() {
		if proj.ServiceProvider(id) != "proxmox" {
			continue
		}
		es, err := h.esSvc.Get(ctx, id)
		if errors.Is(err, externalservice.ErrNotFound) {
			continue
		}
		if err != nil {
			return "", err
		}
		ps, err := h.pveFor(es)
		if err != nil {
			return "", billableUnknown(proj, id, err)
		}
		rows, err := ps.C.ClusterResources(ctx, "vm")
		if err != nil {
			return "", billableUnknown(proj, id, err)
		}
		pool := ps.PoolFor(proj.ID)
		for _, r := range rows {
			if r.Pool == pool && r.Status != "stopped" && r.Template != 1 {
				return "server " + r.Name, nil
			}
		}
	}
	return "", nil
}

// billableUnknown is the refusal when a provider cannot say what the project runs on it. The cause goes to the log, not the tenant.
func billableUnknown(proj *Project, serviceID string, cause error) error {
	slog.Error("project move: read provider", "project", proj.ID, "service", serviceID, "err", cause)
	return httpx.NewError(http.StatusServiceUnavailable, http.StatusServiceUnavailable,
		"A provider of this project cannot be reached, so what the project holds there is not known. Try again later")
}

// HoldForOperatorMove is the hold on an operator's move of an ENABLED or DISABLED project (own profile and organization as they
// will be afterwards): what the client paths apply through holdForProfile, without their refusals about leaving a profile, which
// are the operator's to overrule. True means the move has to disable the project. A move that leaves the paying profile as it is
// holds nothing.
func (h *Handler) HoldForOperatorMove(ctx context.Context, projectID, ownProfileID, organizationID string) (bool, error) {
	proj, err := h.svc.GetProjectByID(ctx, projectID)
	if err != nil {
		return false, err
	}
	enabled := proj.IsEnabled()
	if !enabled && !proj.IsDisabled() {
		return false, nil
	}
	cur, err := h.paidByProfile(ctx, proj)
	if err != nil {
		return false, err
	}
	next, err := h.paidByProfile(ctx, &Project{BillingProfileID: ownProfileID, OrganizationID: organizationID})
	if err != nil {
		return false, err
	}
	if cur == nil && next == nil || cur != nil && next != nil && cur.ID == next.ID {
		return false, nil
	}
	if err := h.holdForProfile(ctx, proj, next); err != nil {
		return false, err
	}
	return enabled && proj.IsDisabled(), nil
}

// sameOrgBillingProfile reports whether a target billing profile belongs to the project's own
// organization — the cross-org attach guard for changeBillingProfile.
func sameOrgBillingProfile(target *billing.BillingProfile, proj *Project) bool {
	return target != nil && proj != nil && target.OrganizationID == proj.OrganizationID
}

// paidByProfile is the profile that pays for the project: its own, else the organization's. Nil when it has none.
func (h *Handler) paidByProfile(ctx context.Context, proj *Project) (*billing.BillingProfile, error) {
	id := proj.BillingProfileID
	if id == "" {
		o, err := h.orgSvc.FindOrganization(ctx, proj.OrganizationID)
		if err != nil || o == nil {
			return nil, err
		}
		id = o.BillingProfileID
	}
	if id == "" {
		return nil, nil
	}
	return h.billing.FindByID(ctx, id)
}

// profileValidForChanging: current balance < 0 or a SUSPENDED profile blocks the change with the
// translated message (trailing space included).
func profileValidForChanging(ctx context.Context, bal *billing.BalanceService, bp *billing.BillingProfile, now time.Time) error {
	b, err := bal.CurrentBalance(ctx, bp.ID, now)
	if err != nil {
		return err
	}
	if b.IsNegative() || bp.Status == billing.StatusSuspended {
		return httpx.BadRequest("The billing profile is not valid for changing. ")
	}
	return nil
}

func (h *Handler) fail(w http.ResponseWriter, err error) {
	// Matched by its answer, not by identity: a wrapped error or a copy (WithCause) is still "being created".
	var he *httpx.HTTPError
	if errors.As(err, &he) && he.Status == errServerBuilding.Status && he.Msg == errServerBuilding.Msg {
		w.Header().Set("Retry-After", "10") // when to ask again; a build can take longer than one wait
	}
	httpx.WriteError(w, err)
}

// answerProject writes the project as an API answer: the document, with `owner` as OwnerSub reads it, and no `owner` when
// that is not a member (a creator who left a project with no OWNER member). It is set on a copy here and not in
// MarshalJSON, which also encodes the project for the store, where `owner` has to stay the creator.
func answerProject(w http.ResponseWriter, p *Project) {
	out := *p
	out.Owner = p.OwnerSub()
	if !p.IsMember(out.Owner) {
		out.Owner = ""
	}
	httpx.OK(w, out)
}

// principal loads the initialized User (400 if not).
func (h *Handler) principal(w http.ResponseWriter, r *http.Request) (*user.User, bool) {
	u, err := h.users.Require(r.Context(), httpx.RC(r.Context()).Sub)
	if err != nil {
		h.fail(w, err)
		return nil, false
	}
	return u, true
}

func (h *Handler) list(w http.ResponseWriter, r *http.Request) {
	u, ok := h.principal(w, r)
	if !ok {
		return
	}
	views, err := h.svc.ListForSub(r.Context(), u.Sub)
	if err != nil {
		h.fail(w, err)
		return
	}
	httpx.List(w, r, views)
}

func (h *Handler) create(w http.ResponseWriter, r *http.Request) {
	u, ok := h.principal(w, r)
	if !ok {
		return
	}
	var req struct {
		Name           string   `json:"name"`
		OrganizationID string   `json:"organizationId"`
		MemberSubs     []string `json:"memberSubs"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	o, err := h.orgSvc.GetOrganizationForUser(r.Context(), req.OrganizationID, u.Sub)
	if err != nil {
		h.fail(w, err)
		return
	}
	if err := h.policy.RequireOrgPermission(r.Context(), u.Sub, o.ID, rbac.ProjectCreate); err != nil {
		h.fail(w, err)
		return
	}
	p, err := h.svc.CreateProject(r.Context(), u.Sub, req.Name, o.ID, req.MemberSubs)
	if err != nil {
		h.fail(w, err)
		return
	}
	h.projectAudit(u, p, audit.ActionCreate)
	answerProject(w, p)
}

func (h *Handler) get(w http.ResponseWriter, r *http.Request) {
	u, ok := h.principal(w, r)
	if !ok {
		return
	}
	p, err := h.svc.GetProject(r.Context(), u.Sub, chi.URLParam(r, "id"))
	if err != nil {
		h.fail(w, err)
		return
	}
	answerProject(w, p)
}

// project loads a project the user is a member of and enforces a project-level
// permission, returning the project on success. Centralizes the gate shared by
// the mutating endpoints. On failure it has already written the response.
func (h *Handler) project(w http.ResponseWriter, r *http.Request, u *user.User, permKey string) (*Project, bool) {
	return h.projectByID(w, r, u, chi.URLParam(r, "id"), permKey)
}

// projectByID is project for the routes that name the project in another path parameter.
func (h *Handler) projectByID(w http.ResponseWriter, r *http.Request, u *user.User, id, permKey string) (*Project, bool) {
	p, err := h.svc.GetProject(r.Context(), u.Sub, id)
	if err != nil {
		h.fail(w, err)
		return nil, false
	}
	if err := h.policy.RequireProjectPermission(r.Context(), u.Sub, p, permKey); err != nil {
		h.fail(w, err)
		return nil, false
	}
	return p, true
}

func (h *Handler) scheduleDeletion(w http.ResponseWriter, r *http.Request) {
	u, ok := h.principal(w, r)
	if !ok {
		return
	}
	proj, ok := h.project(w, r, u, rbac.ProjectDelete)
	if !ok {
		return
	}
	p, err := h.svc.ScheduleDeletion(r.Context(), proj, r.URL.Query().Get("cascade") == "true")
	if err != nil {
		h.fail(w, err)
		return
	}
	h.projectAudit(u, p, audit.ActionDelete)
	_, _ = h.users.DeleteCustomInfo(r.Context(), u.Sub, "lastProject")
	answerProject(w, p)
}

func (h *Handler) deleteNow(w http.ResponseWriter, r *http.Request) {
	u, ok := h.principal(w, r)
	if !ok {
		return
	}
	proj, ok := h.project(w, r, u, rbac.ProjectDelete)
	if !ok {
		return
	}
	p, err := h.svc.DeleteNow(r.Context(), proj.ID)
	if err != nil {
		h.fail(w, err)
		return
	}
	_, _ = h.users.DeleteCustomInfo(r.Context(), u.Sub, "lastProject")
	answerProject(w, p)
}

func (h *Handler) cancelDeletion(w http.ResponseWriter, r *http.Request) {
	u, ok := h.principal(w, r)
	if !ok {
		return
	}
	proj, ok := h.project(w, r, u, rbac.ProjectUpdate)
	if !ok {
		return
	}
	p, err := h.svc.CancelDeletion(r.Context(), proj.ID)
	if err != nil {
		h.fail(w, err)
		return
	}
	_, _ = h.users.DeleteCustomInfo(r.Context(), u.Sub, "lastProject")
	answerProject(w, p)
}

func (h *Handler) rename(w http.ResponseWriter, r *http.Request) {
	u, ok := h.principal(w, r)
	if !ok {
		return
	}
	proj, ok := h.project(w, r, u, rbac.ProjectUpdate)
	if !ok {
		return
	}
	var req struct {
		Name string `json:"name"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	p, err := h.svc.Rename(r.Context(), u.Sub, proj.ID, req.Name)
	if err != nil {
		h.fail(w, err)
		return
	}
	h.projectAudit(u, p, audit.ActionUpdate)
	answerProject(w, p)
}

func (h *Handler) updateOrganization(w http.ResponseWriter, r *http.Request) {
	u, ok := h.principal(w, r)
	if !ok {
		return
	}
	proj, ok := h.project(w, r, u, rbac.ProjectUpdate)
	if !ok {
		return
	}
	// A move takes the project, and what it costs, out of one organization and into another, so it
	// is decided at the organization level on both sides. project:update on the project is not
	// enough: a project OWNER holds it whatever their organization role, and could carry the
	// organization's project off to an organization of their own. Leaving needs what deleting the
	// project from the organization needs, arriving what creating one there needs.
	if proj.OrganizationID != "" {
		for _, perm := range []string{rbac.ProjectUpdate, rbac.ProjectDelete} {
			if err := h.policy.RequireOrgPermission(r.Context(), u.Sub, proj.OrganizationID, perm); err != nil {
				h.fail(w, err)
				return
			}
		}
	}
	var req struct {
		OrganizationID string `json:"organizationId"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	// Validate the user is a member of the TARGET org, and may create projects there.
	target, err := h.orgSvc.GetOrganizationForUser(r.Context(), req.OrganizationID, u.Sub)
	if err != nil {
		h.fail(w, err)
		return
	}
	if err := h.policy.RequireOrgPermission(r.Context(), u.Sub, target.ID, rbac.ProjectCreate); err != nil {
		h.fail(w, err)
		return
	}
	if err := CheckTransition(ActionChangeBilling, proj.Status); err != nil {
		h.fail(w, err)
		return
	}
	// A move changes who pays, so it passes the checks of changeBillingProfile: a project cannot leave a suspended or
	// indebted profile this way. It then pays through the target organization, as a profile of another organization may not
	// stay attached.
	now := time.Now().UTC()
	bal := billing.NewBalanceService(h.billing)
	cur, err := h.paidByProfile(r.Context(), proj)
	if err != nil {
		h.fail(w, err)
		return
	}
	if cur != nil {
		if err := profileValidForChanging(r.Context(), bal, cur, now); err != nil {
			h.fail(w, err)
			return
		}
	}
	expect := proj.Status
	var next *billing.BillingProfile // stays nil for an organization with no profile, or a deleted one
	if target.BillingProfileID != "" {
		if next, err = h.billing.FindByID(r.Context(), target.BillingProfileID); err != nil {
			h.fail(w, err)
			return
		}
	}
	if next != nil {
		if err := profileValidForChanging(r.Context(), bal, next, now); err != nil {
			h.fail(w, err)
			return
		}
	}
	if err := h.holdForProfile(r.Context(), proj, next); err != nil {
		h.fail(w, err)
		return
	}
	// The memberships move with it: only members of the target organization stay (MoveToOrganization). The
	// billing mover bills the source up to the move and starts the target there, in the same transaction.
	if err := h.moveBilling(r.Context(), proj.ID, func(ctx context.Context) error {
		_, err := h.svc.MoveToOrganization(ctx, proj, target.ID, u.Sub, expect)
		return err
	}); err != nil {
		h.fail(w, err)
		return
	}
	answerProject(w, proj)
}

func (h *Handler) getMembers(w http.ResponseWriter, r *http.Request) {
	u, ok := h.principal(w, r)
	if !ok {
		return
	}
	// Names and email addresses of the members: for those who work in the project (cloud read) or
	// manage its members, not for every role that happens to be on it.
	proj, err := h.svc.GetProject(r.Context(), u.Sub, chi.URLParam(r, "id"))
	if err != nil {
		h.fail(w, err)
		return
	}
	if !h.policy.HasProjectPermission(r.Context(), u.Sub, proj, rbac.ProjectManageMembers) {
		if err := h.policy.RequireProjectPermission(r.Context(), u.Sub, proj, rbac.ProjectCloudResourceRead); err != nil {
			h.fail(w, err)
			return
		}
	}
	members, err := h.svc.Members(r.Context(), proj)
	if err != nil {
		h.fail(w, err)
		return
	}
	httpx.List(w, r, members)
}

func (h *Handler) addUserToProject(w http.ResponseWriter, r *http.Request) {
	u, ok := h.principal(w, r)
	if !ok {
		return
	}
	proj, ok := h.project(w, r, u, rbac.ProjectManageMembers)
	if !ok {
		return
	}
	var req struct {
		UserSub string `json:"userSub"`
		Role    string `json:"role"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	p, err := h.svc.AddMember(r.Context(), proj.ID, req.UserSub, req.Role)
	if err != nil {
		h.fail(w, err)
		return
	}
	answerProject(w, p)
}

func (h *Handler) removeUserFromProject(w http.ResponseWriter, r *http.Request) {
	u, ok := h.principal(w, r)
	if !ok {
		return
	}
	proj, ok := h.project(w, r, u, rbac.ProjectManageMembers)
	if !ok {
		return
	}
	p, err := h.svc.RemoveMember(r.Context(), proj.ID, r.URL.Query().Get("sub"))
	if err != nil {
		h.fail(w, err)
		return
	}
	answerProject(w, p)
}

func (h *Handler) updateProjectMemberRole(w http.ResponseWriter, r *http.Request) {
	u, ok := h.principal(w, r)
	if !ok {
		return
	}
	proj, ok := h.project(w, r, u, rbac.ProjectManageMembers)
	if !ok {
		return
	}
	var req struct {
		Role string `json:"role"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	p, err := h.svc.UpdateMemberRole(r.Context(), proj.ID, chi.URLParam(r, "sub"), req.Role)
	if err != nil {
		h.fail(w, err)
		return
	}
	answerProject(w, p)
}
