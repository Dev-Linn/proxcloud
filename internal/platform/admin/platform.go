package admin

// platform.go — the managed-services platform (docs/adr/0009-managed-services-platform-lifecycle.md, design §3.5):
//
//	GET  /admin/platform/bom                              the BOM this release embeds, with its sha256      (service:read)
//	GET  /admin/platform/installations                    every installation                                (service:read)
//	POST /admin/platform/installations                    a new one, in phase draft; "preset" fills what the
//	                                                      spec leaves out                                   (service:manage)
//	GET  /admin/platform/installations/{id}               one                                               (service:read)
//	PUT  /admin/platform/installations/{id}               replace name and spec; refused during a run, on a
//	                                                      stale rev and for fixed fields                    (service:manage)
//	PUT  /admin/platform/installations/{id}/credentials   the CAPI and CSI token secrets, write-only        (service:manage)
//	PUT  /admin/platform/installations/{id}/certificates/{use}  the operator's certificate, key write-only
//	                                                      (platform_cert.go)                                (service:manage)
//	PUT  /admin/platform/installations/{id}/store-acme-token  the Cloudflare API token of the gateway's ACME DNS-01 solver, write-only (platform_cert.go) (service:manage)
//	GET  /admin/platform/installations/{id}/object-store-ca   the internal CA certificate (public PEM) of the gateway (platform_cert.go) (service:read)
//	POST /admin/platform/installations/{id}/preflight     read-only checks against Proxmox                  (service:manage)
//	GET  /admin/platform/installations/{id}/plan          the installed BOM against this release's          (service:read)
//	GET  /admin/platform/installations/{id}?live=1        one, with the components' live sync and health    (service:read)
//	POST /admin/platform/installations/{id}/runs          {kind: apply|remove, confirm} → 202 {runId}       (service:manage)
//	GET  /admin/platform/installations/{id}/runs[/{runId}] the newest runs, or one, with their stages       (service:read)
//	POST /admin/platform/installations/{id}/runs/{runId}/cancel                                             (service:manage)
//	GET  /admin/platform/installations/{id}/seed-kubeconfig a one-hour cluster-admin kubeconfig of the seed  (service:manage)
//	GET  /admin/platform/installations/{id}/platform-kubeconfig a one-hour kubeconfig of the platform cluster that
//	                                                      reads, and opens its ArgoCD                        (service:manage)
//	POST /admin/platform/installations/{id}/seed-credential/rotate  a new stored seed credential; refused
//	                                                      during a run                                       (service:manage)
//	POST /admin/platform/installations/{id}/kubernetes-version  offer the BOM's Kubernetes version to tenants
//	                                                      once its node image is published (platformtenants.go) (service:manage)
//
// The installation routes answer 404 platform_disabled unless PROXCLOUD_PLATFORM_ENABLED is on (SetPlatform); a run
// also needs the runner (SetPlatformRuns, with PROXCLOUD_TEMPLATE_UPDATES_VM_ENABLED), else 409 platform_disabled. No
// route returns a credential: an installation shows only which token ids are stored, a run only fixed text and codes.
// The preflight changes nothing, so the audit middleware skips it; it needs service:manage because it uses the stored
// platform tokens. The exceptions to "no credential" are seed-kubeconfig and platform-kubeconfig, the break-glass
// downloads: they need service:manage although they are GETs, and each writes its own audit entry (actor, which of the
// two and the expiry, never the token).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/mutex-solutions/proxcloud/internal/cloud/pve"
	"github.com/mutex-solutions/proxcloud/internal/durablejobs"
	"github.com/mutex-solutions/proxcloud/internal/platform/audit"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
	"github.com/mutex-solutions/proxcloud/internal/platformlife"
	"github.com/mutex-solutions/proxcloud/internal/templateupdates"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
)

// SetPlatform wires the platform store (PROXCLOUD_PLATFORM_ENABLED). Unwired, the installation routes answer 404.
func (h *Handler) SetPlatform(s *platformlife.Store) { h.platform = s }

// SetPlatformRuns lets POST …/runs enqueue on jobs; cmd/api calls it only where the platform runner runs.
func (h *Handler) SetPlatformRuns(jobs *durablejobs.Store) { h.platformJobs = jobs }

// SetPlatformSDNLock wires the site's SDN apply lock for the tenant path test's throwaway network.
func (h *Handler) SetPlatformSDNLock(l func(ctx context.Context) (release func(), acquired bool, err error)) {
	h.platformSDNLock = l
}

func (h *Handler) routePlatform(r chi.Router) {
	r.Get("/platform/bom", h.platformBOM)
	r.Get("/platform/installations", h.platformList)
	r.Post("/platform/installations", h.platformCreate)
	r.Get("/platform/installations/{id}", h.platformGet)
	r.Put("/platform/installations/{id}", h.platformUpdate)
	r.Put("/platform/installations/{id}/credentials", h.platformCredentials)
	r.Put("/platform/installations/{id}/certificates/{use}", h.platformCertificate)
	r.Put("/platform/installations/{id}/store-acme-token", h.platformStoreACMEToken)
	r.Get("/platform/installations/{id}/object-store-ca", h.platformStoreCA)
	r.Post("/platform/installations/{id}/preflight", h.platformPreflight)
	r.Get("/platform/installations/{id}/tenant-path-probe", h.platformTenantProbe)
	r.Post("/platform/installations/{id}/tenant-path-probe", h.platformTenantProbeStart)
	r.Get("/platform/installations/{id}/plan", h.platformPlan)
	r.Post("/platform/installations/{id}/runs", h.platformRunStart)
	r.Get("/platform/installations/{id}/runs", h.platformRuns)
	r.Get("/platform/installations/{id}/runs/{runId}", h.platformRun)
	r.Post("/platform/installations/{id}/runs/{runId}/cancel", h.platformRunCancel)
	r.Get("/platform/installations/{id}/seed-kubeconfig", h.platformSeedKubeconfig)
	r.Get("/platform/installations/{id}/platform-kubeconfig", h.platformClusterKubeconfig)
	r.Post("/platform/installations/{id}/seed-credential/rotate", h.platformSeedRotate)
	r.Post("/platform/installations/{id}/kubernetes-version", h.platformOfferVersion)
}

func (h *Handler) platformBOM(w http.ResponseWriter, r *http.Request) {
	if !h.require(w, r, serviceReadPerm) {
		return
	}
	if sha := r.URL.Query().Get("sha256"); sha != "" {
		bom, ok := platformlife.Lookup(sha)
		if !ok {
			platformErr(w, http.StatusNotFound, platformlife.CodeBOMUnsupported, "This release does not embed a BOM with that sha256.", nil)
			return
		}
		httpx.OK(w, bom)
		return
	}
	bom, err := platformlife.Current()
	if httpx.WriteError(w, err) {
		return
	}
	httpx.OK(w, bom)
}

// platformGate checks the permission, then the flag; false = the answer went out.
func (h *Handler) platformGate(w http.ResponseWriter, r *http.Request, perm string) bool {
	if !h.require(w, r, perm) {
		return false
	}
	if h.platform == nil {
		platformErr(w, http.StatusNotFound, platformlife.CodePlatformDisabled,
			"Managed services are off on this site: set PROXCLOUD_PLATFORM_ENABLED=true (docs/adr/0009-managed-services-platform-lifecycle.md)", nil)
		return false
	}
	return true
}

func platformErr(w http.ResponseWriter, status int, code, msg string, details map[string]any) {
	d := map[string]any{"code": code}
	for k, v := range details {
		d[k] = v
	}
	httpx.WriteError(w, httpx.NewError(status, status, msg).WithDetails(d))
}

// platformStoreErr answers an error of the store or of a change; false when err is nil.
func platformStoreErr(w http.ResponseWriter, err error) bool {
	var inv *invalidInstallation
	var refused *platformlife.UpgradeRefused
	var noBackup *platformlife.SeedBackupMissing
	var noRoll *platformlife.RollRefused
	switch {
	case err == nil:
		return false
	case errors.As(err, &inv):
		platformErr(w, inv.status, inv.code, inv.msg, map[string]any{"problems": inv.problems})
	case errors.Is(err, platformlife.ErrNotFound):
		platformErr(w, http.StatusNotFound, "not_found", err.Error(), nil)
	case errors.Is(err, platformlife.ErrDuplicate):
		platformErr(w, http.StatusConflict, "installation_exists", err.Error(), nil)
	case errors.Is(err, platformlife.ErrRevConflict):
		platformErr(w, http.StatusConflict, "rev_conflict", err.Error(), nil)
	case errors.Is(err, platformlife.ErrRunActive):
		platformErr(w, http.StatusConflict, "run_active", err.Error(), nil)
	case errors.Is(err, platformlife.ErrObjectStorePreserved):
		platformErr(w, http.StatusConflict, platformlife.CodeObjectStorePreserved, err.Error(), nil)
	case errors.Is(err, platformlife.ErrRegistryPreserved):
		platformErr(w, http.StatusConflict, platformlife.CodeRegistryPreserved, err.Error(), nil)
	case errors.Is(err, platformlife.ErrNoEncryptionKey):
		platformErr(w, http.StatusConflict, "no_encryption_key", err.Error(), nil)
	case errors.Is(err, platformlife.ErrBadConfirm):
		platformErr(w, http.StatusBadRequest, "invalid_confirmation", err.Error(), nil)
	case errors.Is(err, platformlife.ErrBadDeleteData):
		platformErr(w, http.StatusBadRequest, "invalid_delete_data", err.Error(), nil)
	case errors.Is(err, platformlife.ErrNoSeed):
		platformErr(w, http.StatusConflict, "no_seed", err.Error(), nil)
	case errors.Is(err, platformlife.ErrNoCluster):
		platformErr(w, http.StatusConflict, "no_cluster", err.Error(), nil)
	case errors.Is(err, platformlife.ErrBadPart):
		platformErr(w, http.StatusBadRequest, platformlife.CodeBadPart, err.Error(), nil)
	case errors.Is(err, platformlife.ErrNoFunctionWake):
		platformErr(w, http.StatusConflict, "no_function_wake_token", err.Error(), nil)
	case errors.As(err, &noRoll):
		platformErr(w, http.StatusConflict, noRoll.Code, err.Error(), map[string]any{"reasons": noRoll.Reasons})
	case errors.Is(err, platformlife.ErrBadKind):
		platformErr(w, http.StatusBadRequest, "invalid_kind", err.Error(), nil)
	case errors.Is(err, platformlife.ErrRunNotFound):
		platformErr(w, http.StatusNotFound, "not_found", err.Error(), nil)
	case errors.Is(err, platformlife.ErrRunFinished):
		platformErr(w, http.StatusConflict, "run_finished", err.Error(), nil)
	case errors.Is(err, platformlife.ErrBOMNotHere):
		platformErr(w, http.StatusConflict, platformlife.CodeBOMUnsupported, err.Error(), nil)
	case errors.Is(err, platformlife.ErrBadTarget):
		platformErr(w, http.StatusBadRequest, "invalid_target", err.Error(), nil)
	case errors.Is(err, platformlife.ErrSameBOM):
		platformErr(w, http.StatusConflict, "bom_installed", err.Error(), nil)
	case errors.As(err, &noBackup):
		platformErr(w, http.StatusConflict, platformlife.CodeSeedBackupMissing, err.Error(), nil)
	case errors.As(err, &refused):
		platformErr(w, http.StatusConflict, platformlife.CodeUpgradeRefused, err.Error(), map[string]any{"reasons": refused.Reasons})
	default:
		httpx.WriteError(w, err)
	}
	return true
}

// invalidInstallation is a refused installation: 400 invalid_installation (its own rules or the site's) or 409
// fixed_fields, with each problem.
type invalidInstallation struct {
	status    int
	code, msg string
	problems  []string
}

func (e *invalidInstallation) Error() string { return e.msg }

// installationView is an installation as the routes answer it: no credential, only which token ids are stored.
type installationView struct {
	*platformlife.Installation
	Credentials struct {
		CAPI *tokenView `json:"capi,omitempty"`
		CSI  *tokenView `json:"csi,omitempty"`
	} `json:"credentials"`
	// Certificates is what each stored certificate of the operator's says, by use (platform_cert.go); never its key.
	Certificates map[string]pve.LBCertificate `json:"certificates,omitempty"`
	// ObjectStoreHeldBy is what keeps the saved spec.objectStore block from being taken back or changed
	// (platformlife.StoreHeldBy); absent while no run built a store.
	ObjectStoreHeldBy []string `json:"objectStoreHeldBy,omitempty"`
	// StoreACME names whether an ACME solver token is stored (provider only, never the token).
	StoreACME *storeACMEView `json:"storeAcme,omitempty"`
	// RegistryACME is the same for the registry's own token; without one the registry uses the gateway's.
	RegistryACME *storeACMEView `json:"registryAcme,omitempty"`
	// Live is set with ?live=1 only: read from the seed at request time, never stored.
	Live *platformlife.LiveState `json:"live,omitempty"`
	// SchedulerNote is platformlife.SchedulerOffNote while the job scheduler is off, else absent.
	SchedulerNote string `json:"schedulerNote,omitempty"`
	// SiteChanges is in the answer of a save only: what the save wrote into the provider's network config.
	SiteChanges *siteChanges `json:"siteChanges,omitempty"`
}

type tokenView struct {
	TokenID string `json:"tokenId"`
}

type storeACMEView struct {
	Provider string `json:"provider"`
	Stored   bool   `json:"stored"`
}

func (h *Handler) platformView(r *http.Request, in *platformlife.Installation) (*installationView, error) {
	// Answered as a save would store it: an installation saved before v0.9.0 has no controlPlane.replicas, which
	// means 1, and the answer names it (docs/api.md). The stored document is not written.
	in.Normalize()
	v := &installationView{Installation: in}
	if !h.jobsScheduler {
		v.SchedulerNote = platformlife.SchedulerOffNote
	}
	sec, err := h.platform.Secrets(r.Context(), in.ID)
	if err != nil {
		return v, err
	}
	v.ObjectStoreHeldBy = in.StoreHeldBy(sec)
	if sec == nil {
		return v, nil
	}
	if sec.CAPI != nil {
		v.Credentials.CAPI = &tokenView{TokenID: sec.CAPI.TokenID}
	}
	if sec.CSI != nil {
		v.Credentials.CSI = &tokenView{TokenID: sec.CSI.TokenID}
	}
	for use, c := range sec.Certificates {
		if v.Certificates == nil {
			v.Certificates = map[string]pve.LBCertificate{}
		}
		v.Certificates[use] = c.LBCertificate
	}
	if sec.StoreACME != nil && sec.StoreACME.CloudflareToken != "" {
		v.StoreACME = &storeACMEView{Provider: sec.StoreACME.Provider, Stored: true}
	}
	if sec.Registry != nil && sec.Registry.CloudflareToken != "" {
		v.RegistryACME = &storeACMEView{Provider: "cloudflare", Stored: true}
	}
	return v, nil
}

func (h *Handler) platformList(w http.ResponseWriter, r *http.Request) {
	if !h.platformGate(w, r, serviceReadPerm) {
		return
	}
	all, err := h.platform.List(r.Context())
	if httpx.WriteError(w, err) {
		return
	}
	out := make([]*installationView, 0, len(all))
	for i := range all {
		v, err := h.platformView(r, &all[i])
		if httpx.WriteError(w, err) {
			return
		}
		out = append(out, v)
	}
	httpx.List(w, r, out)
}

func (h *Handler) platformGet(w http.ResponseWriter, r *http.Request) {
	if !h.platformGate(w, r, serviceReadPerm) {
		return
	}
	in, err := h.platform.Get(r.Context(), chi.URLParam(r, "id"))
	if platformStoreErr(w, err) {
		return
	}
	v, err := h.platformView(r, in)
	if httpx.WriteError(w, err) {
		return
	}
	if r.URL.Query().Get("live") == "1" {
		sec, err := h.platform.Secrets(r.Context(), in.ID)
		if httpx.WriteError(w, err) {
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		live := platformlife.Live(ctx, in, sec)
		v.Live = &live
	}
	httpx.OK(w, v)
}

// installationRequest is the body of a create and of an update. serviceId, provisionedBy and layout may be left out of
// an update; rev is the one the update read. preset (homelab, standard or custom) fills what the spec leaves out
// (platformlife.ApplyPreset) before the checks and is not stored: the answer carries the whole spec. On an installed
// platform a preset other than custom is refused (409 fixed_fields) and what the spec leaves out of its machines keeps
// the stored values (platformlife.KeepMachines).
type installationRequest struct {
	Name          string            `json:"name"`
	Preset        string            `json:"preset"`
	ServiceID     string            `json:"serviceId"`
	ProvisionedBy string            `json:"provisionedBy"`
	Layout        string            `json:"layout"`
	Spec          platformlife.Spec `json:"spec"`
	Rev           int64             `json:"rev"`
	// DeleteData is the operator's approval to delete a stateful feature's data: "delete the data" only. On an update
	// it lets a save turn an enabled store pair off; any other value is refused.
	DeleteData string `json:"deleteData"`
}

// siteDefaults is platformSiteDefaults for a saved installation, with its audit record.
func (h *Handler) siteDefaults(r *http.Request, in *platformlife.Installation, before map[string]any) *siteChanges {
	var ch *siteChanges
	// The save is stored: its audit record is written whether or not the provider can be read.
	if es, err := h.esSvc.Get(r.Context(), in.ServiceID); err == nil && es != nil {
		ch = h.platformSiteDefaults(r.Context(), in, es)
	}
	after := asSnapshot(in)
	if ch != nil && (len(ch.BlockedCIDRs) > 0 || len(ch.BlockedCIDRsRemoved) > 0 || ch.ZoneWithoutDHCP != "") {
		after["providerNetwork"] = map[string]any{"blockedCidrsAdded": ch.BlockedCIDRs, "blockedCidrsRemoved": ch.BlockedCIDRsRemoved, "zoneWithoutDhcp": ch.ZoneWithoutDHCP}
	}
	audit.RecordSnapshots(r.Context(), before, after)
	return ch
}

// checked fills in from preset, normalizes it and checks it on its own and against its provider's networks. old is
// the installation an update replaces (nil on a create): what its spec already holds is not refused by a rule that came later.
func (h *Handler) checked(r *http.Request, in *platformlife.Installation, preset string, old *platformlife.Installation, approveDelete bool) error {
	var stored *platformlife.Spec
	var heldBy []string
	var sec *platformlife.Secrets
	if old != nil {
		var err error
		if sec, err = h.platform.Secrets(r.Context(), old.ID); err != nil {
			return err
		}
		stored, heldBy = &old.Spec, old.StoreHeldBy(sec)
	}
	if err := in.Spec.PreserveObjectStore(stored, heldBy, approveDelete); err != nil {
		return err
	}
	if err := platformlife.ApplyPreset(preset, &in.Spec, in.BuildsThree()); err != nil {
		return &invalidInstallation{status: http.StatusBadRequest, code: "invalid_installation", msg: "The installation is not valid", problems: []string{err.Error()}}
	}
	es, err := h.esSvc.Get(r.Context(), in.ServiceID)
	if err != nil || es == nil || !es.IsProxmox() {
		return &invalidInstallation{status: http.StatusBadRequest, code: "invalid_installation", msg: "serviceId must name a Proxmox provider",
			problems: []string{"serviceId " + in.ServiceID + " is not a Proxmox provider"}}
	}
	if in.Spec.Storage.Import == "" {
		in.Spec.Storage.Import = es.PVEImportStorage()
	}
	defaultPortalURL(&in.Spec, h.apiBaseURL)
	in.Normalize()
	var problems []string
	if err := in.ValidateForSave(stored); err != nil {
		problems = strings.Split(err.Error(), "\n")
	}
	problems = append(problems, in.ArgoSourceProblems(stored)...)
	problems = append(problems, in.ControlPlaneCountProblems()...)
	problems = append(problems, in.SandboxProblems()...)
	problems = append(problems, in.DatabaseProblems()...)
	problems = append(problems, in.RegistryProblems()...)
	problems = append(problems, in.AutoscaleProblems()...)
	// tls.mode secret: a certificate stored for this installation that serves the domain (none before its first save).
	if sec == nil {
		sec = &platformlife.Secrets{}
	}
	problems = append(problems, in.SandboxTLSProblems(sec.Certificates, time.Now())...)
	problems = append(problems, in.ObjectStoreTLSProblems(sec, time.Now())...)
	problems = append(problems, in.RegistryTLSProblems(sec, time.Now())...)
	if in.Spec.Registry != nil && in.Spec.Registry.Enabled {
		rows, err := h.repo.ListRaw(r.Context(), externalServiceCollection)
		if err != nil {
			return err
		}
		if why := platformlife.RegistryHostTaken(rows, in.ID, in.Spec.Registry.Host); why != "" {
			problems = append(problems, "spec.registry.host: "+why)
		}
	}
	problems = append(problems, in.SiteProblems(platformlife.SiteOf(es))...)
	// One TLS connection to the portal while functions are asked for: refused when sandbox-proxy could not verify it.
	problems = append(problems, in.Spec.FunctionsPortalRefusal(r.Context())...)
	if len(problems) > 0 {
		return &invalidInstallation{status: http.StatusBadRequest, code: "invalid_installation", msg: "The installation is not valid", problems: problems}
	}
	return nil
}

// installationPerms are the permissions a create or an update of an installation with this spec needs beyond
// externalServiceManagePerm. tenants.attach "all" makes the next run attach both providers to every project, which by
// hand needs projectUpdatePerm too (providerattach.go): the spec must not be a way around that key.
func installationPerms(spec platformlife.Spec) []string {
	if spec.Tenants.AttachChoice() == platformlife.AttachAll {
		return []string{projectUpdatePerm}
	}
	return nil
}

// installationGate checks installationPerms; false = the 403 went out.
func (h *Handler) installationGate(w http.ResponseWriter, r *http.Request, spec platformlife.Spec) bool {
	_, granted, _ := h.adminContext(r)
	if missing := missingPerm(granted, installationPerms(spec)); missing != "" {
		httpx.WriteError(w, httpx.Forbidden("Attaching the providers to all projects (spec.tenants.attach: all) needs the permission: "+missing))
		return false
	}
	return true
}

func (h *Handler) platformCreate(w http.ResponseWriter, r *http.Request) {
	if !h.platformGate(w, r, externalServiceManagePerm) {
		return
	}
	var req installationRequest
	if !decodeStrictLimited(w, r, &req, 64<<10) || !h.installationGate(w, r, req.Spec) {
		return
	}
	if _, err := platformlife.ConfirmDeleteData(req.DeleteData); err != nil {
		platformErr(w, http.StatusBadRequest, "invalid_delete_data", err.Error(), nil)
		return
	}
	if h.esSvc == nil {
		httpx.WriteError(w, serviceNotFoundErr(req.ServiceID))
		return
	}
	// A create never approves a delete: it passes false, so a pair it enables or changes is refused.
	in := &platformlife.Installation{Name: req.Name, ServiceID: req.ServiceID, ProvisionedBy: req.ProvisionedBy, Layout: req.Layout,
		Spec: req.Spec, CreatedBy: adminActor(r)}
	if platformStoreErr(w, h.checked(r, in, req.Preset, nil, false)) || platformStoreErr(w, h.platform.Create(r.Context(), in)) {
		return
	}
	httpx.OK(w, &installationView{Installation: in, SiteChanges: h.siteDefaults(r, in, asSnapshot(in))})
}

func (h *Handler) platformUpdate(w http.ResponseWriter, r *http.Request) {
	if !h.platformGate(w, r, externalServiceManagePerm) {
		return
	}
	var req installationRequest
	if !decodeStrictLimited(w, r, &req, 64<<10) || !h.installationGate(w, r, req.Spec) {
		return
	}
	approveDelete, err := platformlife.ConfirmDeleteData(req.DeleteData)
	if err != nil {
		platformErr(w, http.StatusBadRequest, "invalid_delete_data", err.Error(), nil)
		return
	}
	before, after, err := h.platform.Update(r.Context(), chi.URLParam(r, "id"), req.Rev, approveDelete, func(old platformlife.Installation) (*platformlife.Installation, error) {
		next := old
		next.Name, next.Spec = req.Name, req.Spec
		if req.ServiceID != "" {
			next.ServiceID = req.ServiceID
		}
		if req.ProvisionedBy != "" {
			next.ProvisionedBy = req.ProvisionedBy
		}
		if req.Layout != "" {
			next.Layout = req.Layout
		}
		if h.esSvc == nil {
			return nil, serviceNotFoundErr(next.ServiceID)
		}
		if old.Installed() {
			// A preset fills a draft. On a platform that runs it would put its own node, sizes and counts where the
			// spec names none, and the next apply would replace every machine.
			if req.Preset != "" && req.Preset != platformlife.PresetCustom {
				why := "A preset fills the settings of a platform that is not installed yet. This platform is installed: leave preset out and send the settings to change. " +
					"A spec that names no control plane or no node groups keeps the stored ones."
				return nil, &invalidInstallation{status: http.StatusConflict, code: "fixed_fields", msg: why, problems: []string{"preset"}}
			}
			platformlife.KeepMachines(&old.Spec, &next.Spec)
			platformlife.KeepSandbox(&old.Spec, &next.Spec)
			platformlife.KeepDatabases(&old.Spec, &next.Spec)
			platformlife.KeepRegistry(&old.Spec, &next.Spec)
			platformlife.KeepAutoscale(&old.Spec, &next.Spec)
		}
		if why := h.sandboxOffRefused(r.Context(), &old, &next); why != "" {
			return nil, &invalidInstallation{status: http.StatusConflict, code: "sandbox_provider_live", msg: why, problems: []string{"spec.sandbox.placement"}}
		}
		if code, why := h.functionsOffRefused(r.Context(), &old, &next); why != "" {
			return nil, &invalidInstallation{status: http.StatusConflict, code: code, msg: why, problems: []string{"spec.sandbox.functions.enabled"}}
		}
		if err := h.checked(r, &next, req.Preset, &old, approveDelete); err != nil {
			return nil, err
		}
		if why := platformlife.ControlPlaneShrink(&old, &next); why != "" {
			return nil, &invalidInstallation{status: http.StatusConflict, code: "fixed_fields", msg: why, problems: []string{why}}
		}
		if fixed := platformlife.FixedChanges(&old, &next); len(fixed) > 0 {
			return nil, &invalidInstallation{status: http.StatusConflict, code: "fixed_fields",
				msg: "These fields cannot change once the platform was installed (serviceId never): " + strings.Join(fixed, ", "), problems: fixed}
		}
		return &next, nil
	})
	if platformStoreErr(w, err) {
		return
	}
	changes := h.siteDefaults(r, after, asSnapshot(before))
	v, err := h.platformView(r, after)
	if httpx.WriteError(w, err) {
		return
	}
	v.SiteChanges = changes
	httpx.OK(w, v)
}

// asSnapshot is a document as the audit diff reads it. Only installations come here, never their secrets.
func asSnapshot(in *platformlife.Installation) map[string]any {
	b, _ := json.Marshal(in)
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	return m
}

// pveTokenSecret is the shape of a PVE API token secret.
var pveTokenSecret = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// platformCredentials stores the CAPI and the CSI token. Each is optional; the token ids are the ones the
// managed-services script creates, whose ACL rows and fences the preflight checks. The body is never echoed, logged or
// audited beyond the middleware's event (actor, installation id).
// enroll is the other way in, and goes alone: the PC-ENROLL line the root command of step 2 printed
// (platformlife.ParseEnrollLine). A line that is not one, or is of another installation, is a 400 invalid_enrollment;
// a line printed more than five minutes ahead of the portal's clock is a 400 enrollment_clock_ahead; a line stored
// before, or older than the one stored, is a 409 enrollment_replayed. No answer quotes the line.
func (h *Handler) platformCredentials(w http.ResponseWriter, r *http.Request) {
	if !h.platformGate(w, r, externalServiceManagePerm) {
		return
	}
	var req struct {
		CAPI   *platformlife.TokenCredential `json:"capi"`
		CSI    *platformlife.TokenCredential `json:"csi"`
		Enroll string                        `json:"enroll"`
	}
	if !decodeStrictLimited(w, r, &req, 4<<10) {
		return
	}
	id := chi.URLParam(r, "id")
	if req.Enroll != "" {
		if req.CAPI != nil || req.CSI != nil {
			platformErr(w, http.StatusBadRequest, "invalid_credentials", "The credentials are not valid", map[string]any{"problems": []string{"enroll goes without capi and csi"}})
			return
		}
		in, err := h.platform.Get(r.Context(), id)
		if platformStoreErr(w, err) {
			return
		}
		e, err := platformlife.ParseEnrollLine(req.Enroll, in.ID)
		if err == nil {
			err = h.platform.SaveEnrollment(r.Context(), id, e)
		}
		switch {
		case errors.Is(err, platformlife.ErrEnrollAhead):
			platformErr(w, http.StatusBadRequest, "enrollment_clock_ahead", err.Error(), nil)
			return
		case errors.Is(err, platformlife.ErrEnrollReplayed):
			platformErr(w, http.StatusConflict, "enrollment_replayed", err.Error(), nil)
			return
		case errors.Is(err, platformlife.ErrEnrollMalformed), errors.Is(err, platformlife.ErrEnrollOther):
			platformErr(w, http.StatusBadRequest, "invalid_enrollment", err.Error(), nil)
			return
		case platformStoreErr(w, err):
			return
		}
		v, err := h.platformView(r, in)
		if httpx.WriteError(w, err) {
			return
		}
		httpx.OK(w, v)
		return
	}
	var problems []string
	for _, c := range []struct {
		tok  *platformlife.TokenCredential
		want string
	}{{req.CAPI, pve.CAPITokenID}, {req.CSI, pve.CSITokenID}} {
		switch {
		case c.tok == nil:
		case c.tok.TokenID != c.want:
			problems = append(problems, "tokenId must be "+c.want)
		case !pveTokenSecret.MatchString(c.tok.Secret):
			problems = append(problems, "the secret of "+c.want+" is not a PVE token secret (a UUID)")
		}
	}
	if req.CAPI == nil && req.CSI == nil {
		problems = append(problems, "give capi, csi or both")
	}
	if len(problems) > 0 {
		platformErr(w, http.StatusBadRequest, "invalid_credentials", "The credentials are not valid", map[string]any{"problems": problems})
		return
	}
	in, err := h.platform.Get(r.Context(), id)
	if platformStoreErr(w, err) || platformStoreErr(w, h.platform.SaveCredentials(r.Context(), id, req.CAPI, req.CSI)) {
		return
	}
	v, err := h.platformView(r, in)
	if httpx.WriteError(w, err) {
		return
	}
	httpx.OK(w, v)
}

func (h *Handler) platformPreflight(w http.ResponseWriter, r *http.Request) {
	if !h.platformGate(w, r, externalServiceManagePerm) {
		return
	}
	in, err := h.platform.Get(r.Context(), chi.URLParam(r, "id"))
	if platformStoreErr(w, err) {
		return
	}
	checks, err := h.PlatformPreflight(r.Context(), in)
	if httpx.WriteError(w, err) {
		return
	}
	httpx.OK(w, map[string]any{"ok": platformlife.OK(checks), "checks": checks})
}

// platformTenantProbe answers the installation's last tenant path test (404 no_probe when none was run).
func (h *Handler) platformTenantProbe(w http.ResponseWriter, r *http.Request) {
	if !h.platformGate(w, r, serviceReadPerm) {
		return
	}
	p, err := h.platform.Probe(r.Context(), chi.URLParam(r, "id"))
	if httpx.WriteError(w, err) {
		return
	}
	if p == nil {
		platformErr(w, http.StatusNotFound, "no_probe", "The tenant path of this installation was not tested yet.", nil)
		return
	}
	// A probe cut off by an API restart reads as an error, so the page stops waiting for it.
	httpx.OK(w, p.View(time.Now()))
}

// platformTenantProbeStart starts "Test the tenant path" (platformlife.TenantProber) and answers at once with the
// probe as running; GET reads how it ends. It writes to Proxmox (a throwaway network and VM), so the admin audit
// middleware records it like every installation write, and it is refused during a run of the installation. A refusal (409, with its code) comes before anything is created.
func (h *Handler) platformTenantProbeStart(w http.ResponseWriter, r *http.Request) {
	if !h.platformGate(w, r, externalServiceManagePerm) {
		return
	}
	var req struct {
		Node string `json:"node"`
	}
	if r.ContentLength != 0 && !decodeStrictLimited(w, r, &req, 1<<10) {
		return
	}
	ctx := r.Context()
	in, err := h.platform.Get(ctx, chi.URLParam(r, "id"))
	if platformStoreErr(w, err) {
		return
	}
	if run, err := h.platform.ActiveRun(ctx, in.ID); httpx.WriteError(w, err) {
		return
	} else if run != nil {
		platformStoreErr(w, platformlife.ErrRunActive)
		return
	}
	if h.esSvc == nil || h.pveFor == nil {
		httpx.WriteError(w, serviceNotFoundErr(in.ServiceID))
		return
	}
	es, err := h.esSvc.Get(ctx, in.ServiceID)
	if err != nil || es == nil {
		httpx.WriteError(w, serviceNotFoundErr(in.ServiceID))
		return
	}
	portal, err := h.pveFor(es)
	if err != nil {
		httpx.WriteError(w, httpx.BadRequest("Proxmox connection failed: "+err.Error()))
		return
	}
	imported, err := h.importedTemplates(ctx, es.ID)
	if httpx.WriteError(w, err) {
		return
	}
	// The image and the store are a tenant server create's: the provider's catalog, and its default storage profile.
	prober := &platformlife.TenantProber{Portal: portal, Net: es.PVENetworkConfig(), SDNLock: h.platformSDNLock, Load: h.platform.Probe, Save: h.platform.SaveProbe,
		Catalog: es.PVEImageCatalog, Imported: imported,
		DiskStore: func(node string) string {
			return es.PVEStorageProfiles()[es.PVEDefaultStorageProfile()].StorageFor(node)
		}}
	p, err := prober.Start(ctx, in, req.Node, adminActor(r))
	var refused *platformlife.ProbeRefused
	if errors.As(err, &refused) {
		platformErr(w, http.StatusConflict, refused.Code, refused.Message, nil)
		return
	}
	if httpx.WriteError(w, err) {
		return
	}
	// The probe outlives the request: its cleanup must run whatever the client does.
	started := *p
	started.Targets = slices.Clone(p.Targets) // Run writes each target's result
	go prober.Run(context.WithoutCancel(ctx), p)
	httpx.Raw(w, http.StatusAccepted, httpx.Response[platformlife.TenantProbe]{Data: &started})
}

// importedTemplates answers whether a cluster row is a template that Template updates imported for this provider: a
// receipt of this provider whose import finished holds it (Receipt.Holds: node, VM id, name and source digest, not
// deleted since). nil without Template updates. The tenant path test clones only such a template, or one the
// provider's config pins.
// ponytail: reads the newest 500 receipts of all providers; a query by provider when a site has more imports than that.
func (h *Handler) importedTemplates(ctx context.Context, serviceID string) (func(row pve.ClusterResource) bool, error) {
	if h.templateUpdates == nil {
		return nil, nil
	}
	recs, err := h.templateUpdates.Receipts.Recent(ctx, 500)
	if err != nil {
		return nil, err
	}
	return func(row pve.ClusterResource) bool {
		return slices.ContainsFunc(recs, func(r templateupdates.Receipt) bool {
			return r.Payload.ServiceID == serviceID && r.Holds(row)
		})
	}, nil
}

// PlatformPreflight runs the read-only checks of an installation against its provider; a run's first stage calls it.
func (h *Handler) PlatformPreflight(ctx context.Context, in *platformlife.Installation) ([]platformlife.Check, error) {
	if h.esSvc == nil {
		return nil, serviceNotFoundErr(in.ServiceID)
	}
	es, err := h.esSvc.Get(ctx, in.ServiceID)
	if err != nil || es == nil {
		return nil, serviceNotFoundErr(in.ServiceID)
	}
	if h.pveFor == nil {
		return nil, httpx.NewError(http.StatusServiceUnavailable, http.StatusServiceUnavailable, "Proxmox access is not configured")
	}
	portal, err := h.pveFor(es)
	if err != nil {
		return nil, httpx.BadRequest("Proxmox connection failed: " + err.Error())
	}
	sec, err := h.platform.Secrets(ctx, in.ID)
	if err != nil {
		return nil, err
	}
	if sec == nil {
		sec = &platformlife.Secrets{}
	}
	pf := platformlife.Preflight{Installation: in, Site: platformlife.SiteOf(es), Allow: es.PVESandboxEndpoints(), Certificates: sec.Certificates, StoreACME: sec.StoreACME, Registry: sec.Registry,
		Portal: portal, ProviderDisabled: es.IsDisabled(),
		TemplateUpdatesVM: h.templateUpdates != nil && h.templateUpdates.VMEnabled, SchedulerOff: !h.jobsScheduler}
	pf.MintStores, pf.MintZones = platformlife.MintScopeOf(es)
	if in.Status.Seed != nil && len(in.Status.Clusters) > 0 {
		pf.Seed, pf.Workload = platformlife.RollClients(ctx, in, sec)
	}
	if pf.CAPI, err = platformlife.TokenClient(es, sec.CAPI); err != nil {
		return nil, err
	}
	if pf.CSI, err = platformlife.TokenClient(es, sec.CSI); err != nil {
		return nil, err
	}
	if n, err := h.githubCount(ctx); err == nil {
		pf.GitHub = n > 0
	}
	if h.templateUpdates != nil {
		rec := h.templateUpdates.Receipts
		pf.Blocked = func(ctx context.Context, digest string) (bool, error) {
			b, err := rec.Blocked(ctx, digest)
			return b != nil, err
		}
	}
	checks := pf.Run(ctx)
	if in.ObjectStoreBlocked() {
		// With no Proxmox connection, Run returns the store row alone; here it is appended to the rest.
		if !slices.ContainsFunc(checks, func(c platformlife.Check) bool { return c.ID == platformlife.CodeObjectStorePreserved }) {
			checks = append(checks, platformlife.Check{ID: platformlife.CodeObjectStorePreserved, Status: platformlife.CheckFail, Message: platformlife.ErrObjectStorePreserved.Error()})
		}
	}
	return append(checks, h.platformBlockVolumesCheck(ctx, in, es)), nil
}

func (h *Handler) platformPlan(w http.ResponseWriter, r *http.Request) {
	if !h.platformGate(w, r, serviceReadPerm) {
		return
	}
	in, err := h.platform.Get(r.Context(), chi.URLParam(r, "id"))
	if platformStoreErr(w, err) {
		return
	}
	// ?target=<sha256>: the BOM to plan the move to (default: this build's own).
	plan, err := platformlife.PlanFor(in, r.URL.Query().Get("target"))
	if platformStoreErr(w, err) {
		return
	}
	if in.ObjectStoreBlocked() {
		httpx.OK(w, plan)
		return
	}
	// An installed platform's change adds machines: the capacity row says whether they fit, as stage 1 of the apply will.
	if in.Installed() && len(plan.Changes) > 0 {
		if short, err := h.PlatformCapacity(r.Context(), in); err == nil {
			plan.Blocking = append(plan.Blocking, short...)
		}
	}
	if in.Installed() {
		portal := h.platformPortal(r.Context(), in)
		if sec, _ := h.platform.Secrets(r.Context(), in.ID); sec != nil {
			plan.NeedRecord(r.Context(), in, sec, h.imageSite(portal))
		}
		// What the run writes on the site and no BOM names: the cluster firewall rule, when Proxmox does not hold it.
		if portal != nil {
			plan.ListAPIAccess(r.Context(), in, portal)
		}
		// A move that replaces the seed's k3s needs a backup of the seed VM, or the operator's word for one. Without a
		// Proxmox connection none is seen, as the run start decides too.
		plan.NeedSeedBackup(in, func() platformlife.Check { return h.seedBackup(r.Context(), in, portal) })
		// A move that replaces the platform cluster's machines: whether the node image is on every node, where one more
		// machine has room, what blocks a drain and whether the platform is healthy, as stage 1 of the run reads it again.
		plan.NeedRoll(in, func(to platformlife.BOMRef) platformlife.RollRead { return h.rollRead(r.Context(), in, portal, to) })
		// The memory of the platform cluster's control plane, of the settings and of the machines that run.
		plan.NeedControlPlaneMemory(in, func() int { return h.controlPlaneMiB(r.Context(), in) })
		// A change of what a group autoscales between: what runs now, and whether the hosted control planes and what runs on
		// each node let it, as stage 1 of the run reads it again.
		plan.NeedAutoscale(in, func() platformlife.AutoscaleRead {
			sec, _ := h.platform.Secrets(r.Context(), in.ID)
			seed, workload := platformlife.RollClients(r.Context(), in, sec)
			return platformlife.ReadAutoscale(r.Context(), in, seed, workload)
		})
		// Which machines answer for the load balancer addresses, when this apply or move changes it: read from the Applications
		// on the seed, as stage 7 of the run reads them again.
		plan.NeedAnnouncers(in, func() (platformlife.AnnouncersRead, error) {
			sec, _ := h.platform.Secrets(r.Context(), in.ID)
			return platformlife.ReadAnnouncers(r.Context(), in, sec)
		})
		// The members of the tenants' etcd: whether the run adds two, and the room for them, as stage 1 reads it again.
		plan.NeedEtcd(in, func(b *platformlife.BOM) platformlife.EtcdRead {
			return platformlife.ReadEtcd(r.Context(), in, b, h.rollSite(r.Context(), in, portal))
		})
		// Whether the machines of the customers' control planes have CPU to spare, by what they used in the last hour.
		plan.NeedKamajiCPU(r.Context(), in, h.rollSite(r.Context(), in, portal).CAPI)
	}
	httpx.OK(w, plan)
}

// PlatformCapacity is the capacity row of the preflight alone, read now: why the settings do not fit the nodes, or nothing.
// The plan shows it, and a run asks it again right before it holds the memory (platformlife.Runner.Capacity).
func (h *Handler) PlatformCapacity(ctx context.Context, in *platformlife.Installation) ([]string, error) {
	if h.esSvc == nil {
		return nil, nil
	}
	es, err := h.esSvc.Get(ctx, in.ServiceID)
	if err != nil {
		return nil, err
	}
	sec, err := h.platform.Secrets(ctx, in.ID)
	if err != nil || sec == nil {
		return nil, err
	}
	capi, err := platformlife.TokenClient(es, sec.CAPI)
	if err != nil {
		return nil, err
	}
	return platformlife.Preflight{Installation: in, CAPI: capi, Portal: h.platformPortal(ctx, in)}.GrowthBlocking(ctx), nil
}

// platformPortal is the installation's Proxmox with the portal token; nil when the provider or its connection is
// not there.
func (h *Handler) platformPortal(ctx context.Context, in *platformlife.Installation) *pve.Service {
	if h.esSvc == nil || h.pveFor == nil {
		return nil
	}
	es, _ := h.esSvc.Get(ctx, in.ServiceID)
	if es == nil {
		return nil
	}
	portal, err := h.pveFor(es)
	if err != nil {
		return nil
	}
	return portal
}

// controlPlaneMiB is the memory of the smallest control plane machine that runs; 0 when the seed does not say.
func (h *Handler) controlPlaneMiB(ctx context.Context, in *platformlife.Installation) int {
	sec, _ := h.platform.Secrets(ctx, in.ID)
	return platformlife.ReadControlPlaneMiB(ctx, in, sec)
}

// rollRead makes the pre-checks of the platform part of a move to the BOM to that replaces machines, for the plan and
// the run start. Whatever cannot be opened fails the checks that need it.
func (h *Handler) rollRead(ctx context.Context, in *platformlife.Installation, portal *pve.Service, to platformlife.BOMRef) platformlife.RollRead {
	bom, ok := platformlife.Lookup(to.SHA256)
	if !ok {
		return platformlife.RollRead{}
	}
	return platformlife.ReadRoll(ctx, in, bom.BOM, h.rollSite(ctx, in, portal))
}

// imageSite is the part of rollSite that says which node templates are there.
func (h *Handler) imageSite(portal *pve.Service) (site platformlife.RollSite) {
	if portal != nil {
		site.Portal = portal.C
	}
	if h.templateUpdates != nil {
		site.Imports = platformlife.TemplateUpdates{Service: h.templateUpdates}
	}
	return site
}

// rollSite opens what those checks read; a member that cannot be opened stays nil.
func (h *Handler) rollSite(ctx context.Context, in *platformlife.Installation, portal *pve.Service) platformlife.RollSite {
	site := h.imageSite(portal)
	sec, _ := h.platform.Secrets(ctx, in.ID)
	if h.esSvc != nil && sec != nil {
		if es, _ := h.esSvc.Get(ctx, in.ServiceID); es != nil {
			site.CAPI, _ = platformlife.TokenClient(es, sec.CAPI)
		}
	}
	site.Seed, site.Workload = platformlife.RollClients(ctx, in, sec)
	site.ProjectName = h.PlatformProjectName
	return site
}

// PlatformProjectName is a project's name for a message to the operator, "" when it could not be read
// (platformlife.Runner.ProjectName).
func (h *Handler) PlatformProjectName(ctx context.Context, id string) string {
	if h.repo == nil {
		return ""
	}
	doc, _ := h.repo.projectByID(ctx, id)
	name, _ := doc["name"].(string)
	return name
}

// seedBackup is the seed-backup row for the plan and the run start, where a move needs the backup: a warning unless
// an archive was seen, and a warning without a Proxmox connection. It reads with the portal token and, when it is
// stored, with the platform's CAPI token: each sees the seed's archives on other stores (platformlife.SeedBackupCheck).
func (h *Handler) seedBackup(ctx context.Context, in *platformlife.Installation, portal *pve.Service) platformlife.Check {
	if portal == nil {
		return platformlife.Check{ID: "seed-backup", Status: platformlife.CheckWarn,
			Message: "The installation's Proxmox provider could not be opened, so no backup of the seed VM was looked for. " + platformlife.SeedBackupToCheck(in)}
	}
	var capi *pve.Client
	if h.esSvc != nil {
		es, _ := h.esSvc.Get(ctx, in.ServiceID)
		if sec, _ := h.platform.Secrets(ctx, in.ID); es != nil && sec != nil {
			capi, _ = platformlife.TokenClient(es, sec.CAPI)
		}
	}
	return platformlife.SeedBackupCheck(ctx, portal.C, capi, in, time.Now(), true)
}

// platformRunStart starts an apply or a remove: 202 with the run's id, 409 run_active while another run is unfinished.
func (h *Handler) platformRunStart(w http.ResponseWriter, r *http.Request) {
	if !h.platformGate(w, r, externalServiceManagePerm) {
		return
	}
	if h.platformJobs == nil {
		platformErr(w, http.StatusConflict, platformlife.CodePlatformDisabled,
			"Runs need the platform runner: set PROXCLOUD_PLATFORM_ENABLED=true and PROXCLOUD_TEMPLATE_UPDATES_VM_ENABLED=true", nil)
		return
	}
	var req struct {
		Kind    string `json:"kind"`
		Confirm string `json:"confirm"` // "remove <name>": lets a remove go on with the seed gone or the workload silent; "upgrade <name> to <release>" with targetBom
		// TargetBOM makes an apply an upgrade: the sha256 of this build's BOM, which the platform is moved to (GET …/plan
		// says whether it is allowed and what to type). Without it an apply stays on the installed BOM.
		TargetBOM string `json:"targetBom"`
		// SeedBackupTaken: the operator took a backup of the seed VM that the portal cannot see. It answers the 409
		// seed_backup_missing of an upgrade that replaces the seed's k3s, and is recorded on the run and in the audit entry.
		SeedBackupTaken bool `json:"seedBackupTaken"`
		// Part "seed" makes the apply the first of the two parts of an upgrade that replaces the platform cluster's
		// machines (GET …/plan lists the parts): the node image, the seed's k3s and the seed's charts, no tenant touched.
		// Without it such an apply is the platform part, which replaces the machines.
		Part string `json:"part"`
		// RotateFunctionWakeToken makes the apply mint a new wake token of functions in place of the one every apply
		// keeps; sandbox-proxy's replicas are then replaced one at a time. Only for an installation whose functions a run
		// built; recorded on the run and in the audit entry.
		RotateFunctionWakeToken bool `json:"rotateFunctionWakeToken"`
		// DeleteData is the operator's approval to delete a stateful feature's data: "delete the data" only. It lets a
		// Remove, or an apply whose settings turned the store pair off, go past the object_store_preserved refusal.
		DeleteData string `json:"deleteData"`
	}
	if !decodeStrictLimited(w, r, &req, 1<<10) {
		return
	}
	if req.Part != "" && req.Part != platformlife.PartSeed {
		platformStoreErr(w, platformlife.ErrBadPart)
		return
	}
	deleteData, err := platformlife.ConfirmDeleteData(req.DeleteData)
	if err != nil {
		platformStoreErr(w, err)
		return
	}
	backup := platformlife.SeedBackup{Taken: req.SeedBackupTaken}
	var roll platformlife.RollRead
	// The read of Proxmox is here, the decision in StartRun: only for an apply that would start such an upgrade (a
	// Retry names no target), and not when the operator already answers for the backup.
	if req.Kind == platformlife.RunApply {
		if in, err := h.platform.Get(r.Context(), chi.URLParam(r, "id")); err == nil && in.Installed() {
			plan, err := platformlife.PlanFor(in, req.TargetBOM)
			if up := plan.Upgrade; err == nil && up != nil {
				portal := h.platformPortal(r.Context(), in)
				if req.TargetBOM != "" && !backup.Taken && in.Status.Seed != nil && up.MovesSeed() && !up.InProgress {
					backup.Seen = h.seedBackup(r.Context(), in, portal).Status == platformlife.CheckOK
				}
				// The platform part that begins the replacement of the machines: the plan's read again, which StartRun decides on.
				if req.Part == "" && up.Allowed && up.NeedsRollRead(in) && (req.TargetBOM != "" || up.InProgress) {
					roll = h.rollRead(r.Context(), in, portal, up.To)
				}
			}
			if req.TargetBOM != "" {
				roll.ControlPlaneMiB = h.controlPlaneMiB(r.Context(), in)
			}
		}
	}
	run, err := h.platform.StartRun(r.Context(), h.platformJobs, chi.URLParam(r, "id"), req.Kind, adminActor(r), req.Confirm, req.TargetBOM, req.Part, backup, roll, req.RotateFunctionWakeToken, deleteData)
	if platformStoreErr(w, h.namesRegistryFunctions(r.Context(), chi.URLParam(r, "id"), err)) {
		return
	}
	before, after := map[string]any{}, map[string]any{}
	if run.SeedBackupTaken {
		before["seedBackupTaken"], after["seedBackupTaken"] = false, true
	}
	if run.RotateFunctionWake {
		before["rotateFunctionWakeToken"], after["rotateFunctionWakeToken"] = false, true
	}
	if run.DeleteData {
		before["deleteData"], after["deleteData"] = false, true
	}
	if len(after) > 0 {
		audit.RecordSnapshots(r.Context(), before, after)
	}
	httpx.Raw(w, http.StatusAccepted, httpx.Response[map[string]string]{Data: &map[string]string{"runId": run.ID}})
}

func (h *Handler) platformRuns(w http.ResponseWriter, r *http.Request) {
	if !h.platformGate(w, r, serviceReadPerm) {
		return
	}
	runs, err := h.platform.Runs(r.Context(), chi.URLParam(r, "id"), 20)
	if httpx.WriteError(w, err) {
		return
	}
	for i := range runs {
		if runs[i], err = platformlife.RunView(r.Context(), h.platformJobs, runs[i]); httpx.WriteError(w, err) {
			return
		}
	}
	httpx.List(w, r, runs)
}

func (h *Handler) platformRun(w http.ResponseWriter, r *http.Request) {
	if !h.platformGate(w, r, serviceReadPerm) {
		return
	}
	run, err := h.platform.Run(r.Context(), chi.URLParam(r, "runId"))
	if httpx.WriteError(w, err) {
		return
	}
	if run == nil || run.InstallationID != chi.URLParam(r, "id") {
		platformStoreErr(w, platformlife.ErrRunNotFound)
		return
	}
	v, err := platformlife.RunView(r.Context(), h.platformJobs, *run)
	if httpx.WriteError(w, err) {
		return
	}
	httpx.OK(w, v)
}

// platformRunCancel asks a run to stop at its next claim or write; the run ends cancelled and the installation failed.
func (h *Handler) platformRunCancel(w http.ResponseWriter, r *http.Request) {
	if !h.platformGate(w, r, externalServiceManagePerm) {
		return
	}
	id, runID := chi.URLParam(r, "id"), chi.URLParam(r, "runId")
	run, err := h.platform.CancelRun(r.Context(), h.platformJobs, id, runID)
	if platformStoreErr(w, err) {
		return
	}
	v, err := platformlife.RunView(r.Context(), h.platformJobs, *run)
	if httpx.WriteError(w, err) {
		return
	}
	httpx.OK(w, v)
}

// ActionBreakGlass is the audit action of a kubeconfig download, the seed's or the platform cluster's.
const ActionBreakGlass = "BREAK_GLASS"

// ActionRotateCredential is the audit action of a seed credential rotation.
const ActionRotateCredential = "ROTATE_CREDENTIAL"

// breakGlassEvent is the audit entry of a kubeconfig download: who, which installation, which of the two kubeconfigs
// (operation seed-kubeconfig or platform-kubeconfig) and when the token expires. It is built without the token or the
// kubeconfig, so it cannot carry them.
func breakGlassEvent(r *http.Request, in *platformlife.Installation, operation string, expires time.Time) audit.AuditEvent {
	return seedEvent(r, in, ActionBreakGlass, map[string]any{"operation": operation, "expiresAt": expires.UTC().Format(time.RFC3339)})
}

// seedRotateEvent is the audit entry of a seed credential rotation: who, which installation, and the names of the
// token Secret that was stored before and of the one stored now. Like breakGlassEvent it is built without a token.
func seedRotateEvent(r *http.Request, in *platformlife.Installation, from, to string) audit.AuditEvent {
	return seedEvent(r, in, ActionRotateCredential, map[string]any{"operation": "seed-credential-rotate", "fromSecret": from, "toSecret": to})
}

// seedRotateUnfinishedEvent is the entry of a rotation that answered 502, and whether there is one to write: only when
// the stored credential changed all the same (the store committed and a later step failed), so the old token Secrets
// may still be on the seed. A rotation that stored nothing changed nothing and has no entry.
func seedRotateUnfinishedEvent(r *http.Request, before, after *platformlife.Installation) (audit.AuditEvent, bool) {
	if before.Status.Seed == nil || after.Status.Seed == nil || before.Status.Seed.TokenSecret == after.Status.Seed.TokenSecret {
		return audit.AuditEvent{}, false
	}
	ev := seedRotateEvent(r, after, before.Status.Seed.TokenSecret, after.Status.Seed.TokenSecret)
	ev.Outcome, ev.ErrorMessage = audit.OutcomeFailure, "The rotation did not finish: the new credential is stored, and older token Secrets may still be on the seed."
	return ev, true
}

func seedEvent(r *http.Request, in *platformlife.Installation, action string, meta map[string]any) audit.AuditEvent {
	actor := adminActor(r)
	ev := audit.AdminEvent(actor, actor)
	ev.EventContext = audit.ContextPlatform
	ev.Action, ev.ResourceType, ev.ResourceID, ev.ResourceDisplayName = action, "PLATFORM_INSTALLATION", in.ID, in.Name
	ev.ResourceMetadata = meta
	ev.Outcome = audit.OutcomeSuccess
	if ev.Actor != nil {
		ev.Actor.IPAddress = clientIP(r)
		ev.Actor.UserAgent = r.UserAgent()
	}
	return ev
}

// platformSeedKubeconfig hands the operator a kubeconfig of the seed with a one-hour token of the portal's
// service account (cluster-admin).
func (h *Handler) platformSeedKubeconfig(w http.ResponseWriter, r *http.Request) {
	h.breakGlass(w, r, "seed-kubeconfig", platformlife.BreakGlassKubeconfig)
}

// platformClusterKubeconfig hands the operator a kubeconfig of the platform cluster with a one-hour token of its
// break-glass service account: it reads (no Secret), forwards a port to ArgoCD and reads ArgoCD's initial admin
// password (platformlife.PlatformKubeconfig).
func (h *Handler) platformClusterKubeconfig(w http.ResponseWriter, r *http.Request) {
	h.breakGlass(w, r, "platform-kubeconfig", platformlife.PlatformKubeconfig)
}

// breakGlass answers one of the two kubeconfig downloads. The entry is audited before the kubeconfig goes out; one
// that cannot be written keeps it in, and without an audit service no token is asked for. No cache may keep the
// answer. A failure is answered with fixed text: the clusters' own words stay in.
func (h *Handler) breakGlass(w http.ResponseWriter, r *http.Request, operation string,
	mint func(context.Context, *platformlife.Installation, *platformlife.Secrets) (string, time.Time, error)) {
	if !h.platformGate(w, r, externalServiceManagePerm) {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if h.audit == nil {
		httpx.WriteError(w, httpx.NewError(http.StatusServiceUnavailable, http.StatusServiceUnavailable, "The audit log is not available, so no kubeconfig is issued"))
		return
	}
	in, err := h.platform.Get(r.Context(), chi.URLParam(r, "id"))
	if platformStoreErr(w, err) {
		return
	}
	sec, err := h.platform.Secrets(r.Context(), in.ID)
	if httpx.WriteError(w, err) {
		return
	}
	kubeconfig, expires, err := mint(r.Context(), in, sec)
	switch {
	case errors.Is(err, platformlife.ErrNoSeed), errors.Is(err, platformlife.ErrNoCluster):
		platformStoreErr(w, err)
		return
	case errors.Is(err, platformlife.ErrWorkloadAPI):
		platformErr(w, http.StatusBadGateway, platformlife.CodeWorkloadUnreachable, "The platform cluster did not issue a one-hour token", nil)
		return
	case err != nil:
		platformErr(w, http.StatusBadGateway, platformlife.CodeSeedAPIUnreachable, "The seed did not issue a token", nil)
		return
	}
	if err := h.audit.Log(r.Context(), breakGlassEvent(r, in, operation, expires)); httpx.WriteError(w, err) {
		return
	}
	httpx.OK(w, map[string]any{"kubeconfig": kubeconfig, "expiresAt": expires.UTC()})
}

// platformSeedRotate replaces the stored seed credential with a new token Secret's and deletes the old Secret.
// Refused while a run is unfinished: the run holds the credential it loaded. A rotation that finished is audited as
// ROTATE_CREDENTIAL with the two Secret names; so is one that answered 502 after the new credential was stored, with
// outcome FAILURE.
func (h *Handler) platformSeedRotate(w http.ResponseWriter, r *http.Request) {
	if !h.platformGate(w, r, externalServiceManagePerm) {
		return
	}
	id := chi.URLParam(r, "id")
	in, err := h.platform.Get(r.Context(), id)
	if platformStoreErr(w, err) {
		return
	}
	if run, err := h.platform.ActiveRun(r.Context(), id); httpx.WriteError(w, err) {
		return
	} else if run != nil {
		platformStoreErr(w, platformlife.ErrRunActive)
		return
	}
	sec, err := h.platform.Secrets(r.Context(), id)
	if httpx.WriteError(w, err) {
		return
	}
	err = platformlife.RotateSeedCredential(r.Context(), in, sec, func(ctx context.Context, old, next, token string) error {
		return h.platform.SetSeedToken(ctx, id, old, next, token)
	})
	switch {
	case errors.Is(err, platformlife.ErrNoSeed), errors.Is(err, platformlife.ErrRunActive), errors.Is(err, platformlife.ErrRevConflict),
		errors.Is(err, platformlife.ErrNoEncryptionKey), errors.Is(err, platformlife.ErrNotFound):
		platformStoreErr(w, err)
		return
	case err != nil: // fixed text: the seed's own words stay in
		// The store may have committed before the step that failed: that change is audited too (best effort; a read
		// that fails here leaves no entry).
		if after, gerr := h.platform.Get(r.Context(), id); gerr == nil && h.audit != nil {
			if ev, ok := seedRotateUnfinishedEvent(r, in, after); ok {
				h.audit.LogEvent(ev)
			}
		}
		platformErr(w, http.StatusBadGateway, platformlife.CodeSeedAPIUnreachable,
			"The rotation did not finish. status.seed.tokenSecret names the credential that is stored; rotate again to delete the older token Secrets.", nil)
		return
	}
	after, err := h.platform.Get(r.Context(), id)
	if platformStoreErr(w, err) {
		return
	}
	// The rotation's own entry (the audit middleware skips this route: its row would read CREATE and say nothing).
	// Written after the fact and never a reason to fail: the old token is already revoked.
	if h.audit != nil {
		h.audit.LogEvent(seedRotateEvent(r, after, in.Status.Seed.TokenSecret, after.Status.Seed.TokenSecret))
	}
	v, err := h.platformView(r, after)
	if httpx.WriteError(w, err) {
		return
	}
	httpx.OK(w, v)
}

// PlatformRegister creates or adopts one provider row of a managed-services installation from a stage 10 body and
// answers its id. A row is the installation's by config.provider plus config.platformInstallationId; on an adopted
// row only the keys stage 10 owns, the kubeconfig and the object store's admin keys (when the body carries them, as
// a re-apply after a Remove mints new root keys) are rewritten. The list and the insert run in one transaction
// under the installation's run lock, so two runners cannot both find no row and both create one. A body the provider
// validation refuses is ErrProviderConflict: no retry changes it. An object-store row refused by its live connection
// check is ErrObjectStoreUnavailable instead: the store may answer at the next look.
func (h *Handler) PlatformRegister(ctx context.Context, body map[string]any) (id string, err error) {
	cfg, _ := body["config"].(map[string]any)
	installation, _ := cfg[platformlife.ProviderMarker].(string)
	err = h.repo.db.WithTx(ctx, func(ctx context.Context) error {
		if err := h.repo.db.LockXact(ctx, "platform-run:"+installation); err != nil {
			return err
		}
		if cfg["provider"] == "kamaji" { // it names the installation's Proxmox provider, which must stay until this commits
			if err := h.repo.db.LockXact(ctx, externalservice.PVEProvidersLock); err != nil {
				return err
			}
		}
		// Two installations that register one registry host at once: the second sees the row of the first.
		if reg, _ := cfg["registry"].(map[string]any); reg != nil {
			if err := h.repo.db.LockXact(ctx, fmt.Sprint("registry-host:", reg["host"])); err != nil {
				return err
			}
		}
		rows, err := h.repo.ListRaw(ctx, externalServiceCollection)
		if err != nil {
			return err
		}
		row, err := platformlife.AdoptProvider(rows, body)
		if err != nil {
			return err
		}
		if row != nil {
			rowCfg, _ := row["config"].(map[string]any)
			if err := h.kamajiComputeErr(ctx, rowCfg); err != nil {
				return fmt.Errorf("%w: %v", platformlife.ErrProviderConflict, err)
			}
		}
		if row == nil {
			row, err = h.createExternalService(ctx, body)
			var refused *httpx.HTTPError
			if errors.As(err, &refused) && refused.Status >= 400 && refused.Status < 500 {
				if errors.Is(refused.Cause, errObjectStoreCheck) {
					return fmt.Errorf("%w: %s", platformlife.ErrObjectStoreUnavailable, refused.Msg)
				}
				return fmt.Errorf("%w: %s", platformlife.ErrProviderConflict, refused.Msg)
			}
			id, _ = row["_id"].(string)
			return err
		}
		secret, _ := body["secret"].(map[string]any)
		rowSecret := ensureMap(row, "secret")
		kubeconfig, _ := secret["kubeconfig"].(string)
		setSecretLeaf(h, rowSecret, "kubeconfig", kubeconfig)
		// The store's admin keys too: a re-apply after a Remove mints new root keys, and the row would otherwise
		// keep the old ones (every admin call then fails 403). The database provider's internal-store admin
		// credential follows the same rule. A body without config.database.backup (object storage off, or before its
		// credential exists) clears the backup secret keys along with the block: an adopted row must not keep a
		// stale backup credential.
		keys := []string{"adminAccessKey", "adminSecretKey", "backupAccessKey", "backupSecretKey", "signingKey", "pullKey"}
		bodyCfg, _ := body["config"].(map[string]any)
		bodyDB, _ := bodyCfg["database"].(map[string]any)
		if _, has := bodyDB["backup"].(map[string]any); has {
			keys = append(keys, "backupAdminAccessKey", "backupAdminSecretKey")
		} else {
			delete(rowSecret, "backupAdminAccessKey")
			delete(rowSecret, "backupAdminSecretKey")
		}
		for _, key := range keys {
			value, _ := secret[key].(string)
			setSecretLeaf(h, rowSecret, key, value)
		}
		id, _ = row["_id"].(string)
		return h.repo.ReplaceDoc(ctx, externalServiceCollection, id, row)
	})
	return id, err
}

// PlatformDisable sets the provider rows of an installation DISABLED (Remove), each with a note of the status it had,
// which the next install's stage 10 gives back (platformlife.DisableProvider, AdoptProvider).
func (h *Handler) PlatformDisable(ctx context.Context, installationID string) error {
	rows, err := h.repo.ListRaw(ctx, externalServiceCollection)
	if err != nil {
		return err
	}
	for _, row := range rows {
		cfg, _ := row["config"].(map[string]any)
		if cfg[platformlife.ProviderMarker] != installationID || !platformlife.DisableProvider(row) {
			continue
		}
		id, _ := row["_id"].(string)
		if err := h.repo.ReplaceDoc(ctx, externalServiceCollection, id, row); err != nil {
			return err
		}
	}
	return nil
}
