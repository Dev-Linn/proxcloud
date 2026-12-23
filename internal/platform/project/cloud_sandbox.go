package project

// cloud_sandbox.go — the SANDBOX legs of cloudCreate / cloudDelete / cloudAction /
// cloudResourceList for a sandbox provider (gVisor pods on the sandbox cluster; nothing on PVE,
// dbaas precedent). See internal/cloud/sandbox and docs/managed-sandbox.md §3.
//
// What adds usage (create, exec, a longer timeout) passes three checks first: the suspension gate
// (refuseNewUsage, then the billing profile), the provider's release gates (sandboxReleaseGate) and,
// on create, the project's sandbox quota (D10, checked against the live cluster).

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/cloud"
	"github.com/mutex-solutions/proxcloud/internal/cloud/kamajik8s"
	"github.com/mutex-solutions/proxcloud/internal/cloud/providers"
	"github.com/mutex-solutions/proxcloud/internal/cloud/sandbox"
	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/billing"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
	"github.com/mutex-solutions/proxcloud/internal/platform/user"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
)

// sandboxService builds the service for es, writing the 503 itself when it cannot.
func (h *Handler) sandboxService(w http.ResponseWriter, es *externalservice.ExternalService) (*sandbox.Service, bool) {
	if h.sandboxFor == nil {
		httpx.Err(w, http.StatusServiceUnavailable, http.StatusServiceUnavailable, "sandboxes are not configured")
		return nil, false
	}
	ss, err := h.sandboxFor(es)
	if err != nil {
		slog.Error("sandbox: build service", "service", es.ID, "err", err)
		httpx.Err(w, http.StatusServiceUnavailable, http.StatusServiceUnavailable, "sandboxes are not available")
		return nil, false
	}
	return ss, true
}

// sandboxBillingGate refuses new sandbox usage (create, exec, a longer timeout) for a project that
// cannot be billed: refuseNewUsage first (deleting or DISABLED, an operator's disable and a billing
// suspension alike), then the billing profile (own, or the org's) must not be SUSPENDED, which
// covers the moment between a profile's suspension and the walk that disables its projects.
// Sandboxes start in seconds and an agent can start many, so this sits on the request itself.
func (h *Handler) sandboxBillingGate(ctx context.Context, proj *Project) error {
	if err := refuseNewUsage(proj); err != nil {
		return err
	}
	if proj.Status != StatusEnabled {
		return errSandboxForbidden("the project is not active")
	}
	if h.billing == nil {
		return nil
	}
	bpID, err := h.resolveBillingProfileID(ctx, proj)
	if err != nil {
		return err
	}
	if bpID == "" {
		return nil // billing not set up for this project: nothing to gate on (same as other resources)
	}
	profile, err := h.billing.FindByID(ctx, bpID)
	if err != nil {
		return err
	}
	if profile != nil && profile.Status == billing.StatusSuspended {
		return errSandboxForbidden("the billing profile is suspended")
	}
	return nil
}

// sandboxGateTTL is how long a release-gate verdict is reused before the next create asks again.
const sandboxGateTTL = time.Minute

// sandboxGateRefreshBound is how long a check the wake path started in the background (wakeReleaseGate) is waited for:
// a check that has not answered by then is no longer covered by the verdict before it, and the next wake asks itself.
var sandboxGateRefreshBound = 30 * time.Second

type gateVerdict struct {
	at  time.Time // when the check that gave it started
	err error
	// refreshing is when the wake path started a check of this verdict in the background; zero when none runs.
	refreshing time.Time
}

// sandboxReleaseGate is nil when the provider's three release gates hold (docs/managed-sandbox.md §3). Fail closed: no
// gate checker wired, or any gate not holding, refuses. The verdict is cached per provider for sandboxGateTTL, a
// failure included, so a broken gate costs one check a minute and not one per request.
func (h *Handler) sandboxReleaseGate(ctx context.Context, es *externalservice.ExternalService) error {
	if h.sandboxGates == nil {
		return errors.New("no release-gate checker is wired")
	}
	h.gateMu.Lock()
	v, ok := h.gateCache[es.ID]
	h.gateMu.Unlock()
	if ok && time.Since(v.at) < sandboxGateTTL {
		return v.err
	}
	return h.checkReleaseGates(ctx, es)
}

// wakeReleaseGate is sandboxReleaseGate for a function wake, which a request is held on (rc.1 drill, F2-a: the check
// took 1.85 s of a 6.9 s cold start, on every wake after an idle minute). A verdict that the gates held is answered
// also once it is stale, and checked again in the background, one check per provider at a time; the next wakes get
// the new verdict. It waits for a check of its own, as sandboxReleaseGate does, when there was never a verdict, when
// the last one was a refusal, and when the background check has not answered within sandboxGateRefreshBound.
//
// Why a stale "the gates hold" may let a wake through: the gates vouch for the sandbox cluster's isolation, and a
// function that is already warm keeps serving on that cluster whatever they say now (only a start asks them). A wake
// starts one instance of a deployment that passed them when it was rolled out, as a warm function runs one. What the
// stale verdict adds to the minute the cache already reuses a verdict for is the time of one check (sandboxGateRefreshBound
// at most) after the first wake that finds it stale; from then on the new verdict decides. The switches that stop
// usage at once are not cached and still run on every wake: the job scheduler, the project's billing, a provider that
// is disabled or no longer offers functions. Creates, deployments, rollbacks, resumes and every sandbox use still wait
// for a fresh verdict.
func (h *Handler) wakeReleaseGate(ctx context.Context, es *externalservice.ExternalService) error {
	h.gateMu.Lock()
	v, ok := h.gateCache[es.ID]
	held := ok && v.err == nil && h.sandboxGates != nil && (v.refreshing.IsZero() || time.Since(v.refreshing) < sandboxGateRefreshBound)
	if held && time.Since(v.at) >= sandboxGateTTL && v.refreshing.IsZero() {
		v.refreshing = time.Now()
		h.gateCache[es.ID] = v
		go func() {
			bg, cancel := context.WithTimeout(context.WithoutCancel(ctx), sandboxGateRefreshBound)
			defer cancel()
			if err := h.checkReleaseGates(bg, es); err != nil {
				slog.Error("sandbox: release gates do not hold (checked in the background for a wake)", "service", es.ID, "err", err)
			}
		}()
	}
	h.gateMu.Unlock()
	if held {
		return nil
	}
	return h.sandboxReleaseGate(ctx, es)
}

// checkReleaseGates asks the gates and caches the verdict, unless a check that started later has already answered.
func (h *Handler) checkReleaseGates(ctx context.Context, es *externalservice.ExternalService) error {
	started := time.Now()
	err := sandbox.GatesErr(h.sandboxGates(ctx, es))
	h.gateMu.Lock()
	if h.gateCache == nil {
		h.gateCache = map[string]gateVerdict{}
	}
	if v, ok := h.gateCache[es.ID]; !ok || !v.at.After(started) {
		h.gateCache[es.ID] = gateVerdict{at: started, err: err}
	}
	h.gateMu.Unlock()
	return err
}

// errSandboxesUnavailable is what a tenant sees while a release gate does not hold: the reason is the operator's.
var errSandboxesUnavailable = httpx.NewError(http.StatusServiceUnavailable, http.StatusServiceUnavailable,
	"Sandboxes are not available on this location right now. Try again later or contact your platform operator.")

// sandboxUsageGate is the suspension gate plus the release gates, for anything that adds usage.
func (h *Handler) sandboxUsageGate(ctx context.Context, proj *Project, es *externalservice.ExternalService) error {
	if err := h.sandboxBillingGate(ctx, proj); err != nil {
		return err
	}
	if es.IsDisabled() { // an operator switched the provider off: what runs may finish, nothing new starts
		return errSandboxesUnavailable
	}
	if err := h.sandboxReleaseGate(ctx, es); err != nil {
		slog.Error("sandbox: release gates do not hold, usage refused", "service", es.ID, "project", proj.ID, "err", err)
		return errSandboxesUnavailable
	}
	return nil
}

type sandboxForbidden string

func (e sandboxForbidden) Error() string { return string(e) }

func errSandboxForbidden(msg string) error { return sandboxForbidden(msg) }

// sandboxFail writes a sandbox error as HTTP (see sandboxHTTPError); anything unmapped goes
// through h.fail.
func (h *Handler) sandboxFail(w http.ResponseWriter, err error) {
	if status, msg, ok := sandboxHTTPError(err); ok {
		if status == http.StatusServiceUnavailable {
			slog.Error("sandbox: cluster error", "err", err)
		}
		httpx.Err(w, status, status, msg)
		return
	}
	h.fail(w, err)
}

// sandboxHTTPError is the sandbox error contract (docs/managed-sandbox.md). Errors coming back
// from the sandbox cluster's API server are classified here rather than surfacing as a 500:
//   - ResourceQuota rejections ("exceeded quota", the backstop behind the create-time limits) → 429
//   - Kubernetes validation (400/422) and exec start failures (e.g. executable not found) → 400
//   - an unreachable cluster or any other Kubernetes error → 503 (operator problem, logged)
//   - a sandbox that did not start in time → 503 naming the phase it stopped in (scheduling, image-pull, runtime)
func sandboxHTTPError(err error) (status int, msg string, ok bool) {
	var forbidden sandboxForbidden
	var kerr *kamajik8s.APIError
	var startup *sandbox.StartupError
	switch {
	case errors.Is(err, sandbox.ErrManagedSavedStartHeld):
		return http.StatusForbidden, sandbox.ErrManagedSavedStartHeld.Error(), true
	case errors.Is(err, errRuntimePinState):
		return http.StatusServiceUnavailable, err.Error(), true
	case errors.As(err, &forbidden):
		return http.StatusForbidden, "Cannot start a sandbox: " + err.Error(), true
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		// A startup that ran out of time says where it stood: its reasons are public ones (sandbox.StartupProgress).
		if errors.As(err, &startup) {
			return http.StatusServiceUnavailable, startup.Error(), true
		}
		return http.StatusServiceUnavailable, "sandbox operation did not finish before its deadline", true
	case errors.Is(err, sandbox.ErrQuotaExceeded):
		return http.StatusTooManyRequests, err.Error(), true
	case errors.Is(err, sandbox.ErrNoGPUCapacity), errors.Is(err, sandbox.ErrNoCapacity):
		return http.StatusConflict, err.Error(), true
	case errors.Is(err, sandbox.ErrNotFound):
		return http.StatusNotFound, "sandbox not found", true
	case errors.Is(err, errSandboxBusy):
		return http.StatusConflict, err.Error(), true
	case errors.Is(err, kamajik8s.ErrUnreachable):
		return http.StatusServiceUnavailable, "sandboxes are not available", true
	case errors.As(err, &kerr):
		switch {
		case kerr.Status == http.StatusForbidden && strings.Contains(kerr.Message, "exceeded quota"):
			return http.StatusTooManyRequests, sandbox.ErrQuotaExceeded.Error() + ": the project's sandbox resources are in use", true
		case kerr.Status == http.StatusBadRequest || kerr.Status == http.StatusUnprocessableEntity:
			return http.StatusBadRequest, kerr.Message, true
		default:
			return http.StatusServiceUnavailable, "sandboxes are not available", true
		}
	}
	return 0, "", false
}

// sandboxCreate handles the SANDBOX leg of cloudCreate.
func (h *Handler) sandboxCreate(w http.ResponseWriter, r *http.Request, u *user.User, proj *Project, es *externalservice.ExternalService, req providers.CreateRequest) {
	if req.Type != cloud.TypeSandbox {
		h.fail(w, httpx.BadRequest("A sandbox service only provisions SANDBOX resources"))
		return
	}
	if err := h.sandboxUsageGate(r.Context(), proj, es); err != nil {
		h.sandboxFail(w, err)
		return
	}
	ss, ok := h.sandboxService(w, es)
	if !ok {
		return
	}
	spec, err := sandbox.SpecFromData(proj.ID, req.Data)
	if err != nil {
		h.fail(w, httpx.BadRequest(err.Error()))
		return
	}
	// A project's own template (E2B-built) by name, name:tag or id; anything else is a built-in.
	custom, customName, source, err := h.resolveRuntimeCreateTemplate(r.Context(), proj.ID, spec.Template)
	if errors.Is(err, sandbox.ErrBadTemplate) {
		h.fail(w, httpx.BadRequest(err.Error()))
		return
	}
	if err != nil {
		h.fail(w, err)
		return
	}
	spec.RuntimeSource = source
	if custom != nil {
		spec.Custom, spec.Template = custom, customName
	}
	q := es.SandboxProjectQuota(proj.Quota)
	spec.Quota = &q
	if err := spec.Validate(ss.Config()); err != nil {
		h.fail(w, httpx.BadRequest(err.Error()))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), ss.Config().Startup.Duration()+time.Minute)
	defer cancel()
	saved, err := h.createSandboxResource(ctx, proj, es, ss, &spec)
	if err != nil {
		h.sandboxFail(w, err)
		return
	}
	c := &e2bCaller{user: u, proj: proj, es: es, ss: ss}
	if err := h.waitRuntimeCreateReady(ctx, c, saved, &spec); err != nil {
		h.cleanupFailedStartup(ctx, c, saved)
		// Every start that did not succeed answers 503 with its phase, also one whose sandbox went while it started
		// (sandboxHTTPError: 404): the answer of the SDK-compatible create.
		if startup := (*sandbox.StartupError)(nil); errors.As(err, &startup) {
			slog.Error("sandbox: cluster error", "err", err)
			httpx.Err(w, http.StatusServiceUnavailable, http.StatusServiceUnavailable, startup.Error())
			return
		}
		h.sandboxFail(w, err)
		return
	}
	if err := startupResponseAlive(ctx, saved.Data); err != nil {
		h.cleanupFailedStartup(ctx, c, saved)
		h.sandboxFail(w, err)
		return
	}
	h.cloudResourceAudit(u, proj, "CLOUD_RESOURCE_CREATE", "", saved)
	httpx.OK(w, *saved)
}

// pauseRefusal is what of a create's autoPause and autoResume this location cannot honour (nil = all of it). Without
// pause here, an autoPause sandbox would be deleted at its timeout, not paused: refuse rather than lose files.
// autoResume needs autoPause and the wake token sandbox-proxy calls with.
func (h *Handler) pauseRefusal(cfg sandbox.Config, spec *sandbox.Spec) error {
	switch {
	case spec.AutoResume && !spec.AutoPause:
		return httpx.BadRequest("autoResume needs autoPause")
	case spec.AutoPause && !h.snapshotsAvailable(cfg):
		return httpx.BadRequest("autoPause is not available at this location")
	case spec.AutoResume && cfg.ProxyWakeToken == "":
		return httpx.BadRequest("autoResume is not available at this location")
	case (spec.AutoPause || spec.AutoResume) && !sandbox.SavedLifecycleAvailable(cfg):
		return sandbox.ErrManagedSavedStartHeld
	}
	return nil
}

// sandboxMaxMachines is how many machines the autoscaler may keep for es's sandboxes, off the Proxmox provider that
// holds them (config.sandbox.maxMachines); 0 when they do not autoscale, and when that provider cannot be read: a create
// with no room is then refused at once, as without an autoscaler.
func (h *Handler) sandboxMaxMachines(ctx context.Context, es *externalservice.ExternalService) int {
	id := es.SandboxProxmoxServiceID()
	if id == "" || h.esSvc == nil {
		return 0
	}
	pes, err := h.esSvc.Get(ctx, id)
	if err != nil || pes == nil {
		return 0
	}
	cfg, _ := pes.PVESandboxConfig()
	return cfg.MaxMachines
}

// createSandboxResource creates the sandbox on the cluster and its cache row (shared by the
// native API, which the console and the MCP create_sandbox tool use, and the E2B-compatible one).
// spec must already be validated; the pause checks run here so neither create can skip them.
func (h *Handler) createSandboxResource(ctx context.Context, proj *Project, es *externalservice.ExternalService, ss *sandbox.Service, spec *sandbox.Spec) (*cloud.CloudResource, error) {
	if err := h.pauseRefusal(ss.Config(), spec); err != nil {
		return nil, err
	}
	// This copy owns all mutable maps/pointers from here through low-level Consume.
	caller := spec
	frozen := sandbox.CloneCreateSpec(*spec)
	spec = &frozen
	// The advisory capacity check runs before any runtime pin is committed: a request that cannot
	// fit refuses with 409 and leaves no owner, pin or hold behind. One that waits for a machine the autoscaler adds
	// passes, and its pin stays in state unknown when the wait ends with 503. The scheduler stays the authority.
	if err := ss.CheckCapacity(ctx, spec, h.sandboxMaxMachines(ctx, es)); err != nil {
		return nil, err
	}
	owner, pinStore, err := h.prepareRuntimeCreate(ctx, proj, es, ss, spec)
	caller.ID = spec.ID
	if err != nil {
		return nil, err
	}
	// Preserve the trusted frozen identity/defaults used by the later CREATE-only
	// readiness check, not the pre-freeze alias or caller-owned map pointers.
	*caller = sandbox.CloneCreateSpec(*spec)
	var data map[string]any
	err = h.withSandboxStart(ctx, es.ID, func(tc context.Context) error { var e error; data, e = ss.CreateSandbox(tc, spec); return e })
	caller.ID = spec.ID
	if err != nil {
		if owner != nil {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
			defer cancel()
			if pinStore.CancelUnusedRuntimeDispatch(cleanup, spec.RuntimePins) == nil {
				h.runtimeFailUnused(cleanup, pinStore, owner)
			} else {
				h.runtimeUnknownDetached(cleanup, pinStore, owner)
			}
			return nil, &runtimePinHold{operation: owner.ID}
		}
		return nil, err
	}
	now := time.Now().UTC()
	region := proj.ServiceRegion(es.ID)
	if region == "" {
		region = es.SandboxRegion()
	}
	saved, err := h.cloud.Insert(ctx, &cloud.CloudResource{
		ServiceID: es.ID, Region: region, ProjectID: proj.ID,
		Type: cloud.TypeSandbox, ExternalID: spec.ID,
		Data: data, CreatedAt: &now, UpdatedAt: &now,
	})
	if err != nil {
		// The CR exists but the row does not: delete the CR rather than leave an unbilled sandbox.
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		if derr := ss.DeleteSandbox(cleanup, proj.ID, spec.ID); derr != nil {
			slog.Error("sandbox: delete after failed cache insert", "sandbox", spec.ID, "err", derr)
		}
		if owner != nil {
			h.runtimeUnknownDetached(cleanup, pinStore, owner)
			return nil, &runtimePinHold{operation: owner.ID}
		}
		return nil, err
	}
	return saved, nil
}

// sandboxDelete handles the SANDBOX leg of cloudDelete: delete the CR (the pod goes with it) and end the cache row. A
// sandbox that ran keeps its row as DELETED with its end, which the charge bills up to and the next read archives;
// one that never ran is archived at once.
func (h *Handler) sandboxDelete(ctx context.Context, es *externalservice.ExternalService, proj *Project, cr *cloud.CloudResource) error {
	return h.sandboxEnd(ctx, es, proj, cr, true)
}

// sandboxEnd deletes the sandbox and ends its row. read: read the sandbox first (refreshSandboxRow), so the row ends
// with what the cluster knows. The cleanup of a failed start does not read: a pod that turned Ready after the start gave
// up must not make its row billable (cleanupFailedStartup).
func (h *Handler) sandboxEnd(ctx context.Context, es *externalservice.ExternalService, proj *Project, cr *cloud.CloudResource, read bool) error {
	if h.sandboxFor == nil {
		return fmt.Errorf("sandboxes are not configured")
	}
	if cr.Data["status"] == sandbox.StatusDeleted {
		return nil // already ended; its end time must not move
	}
	ss, err := h.sandboxFor(es)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	if read {
		refreshSandboxRow(ctx, ss, proj.ID, cr, now)
	}
	if err := ss.DeleteSandbox(ctx, proj.ID, cr.ExternalID); err != nil {
		return err
	}
	if rs, _ := cr.Data["runningSince"].(string); rs != "" {
		cr.Data = sandbox.MarkDeleted(cr.Data, now)
		cr.UpdatedAt = &now
		_, err := h.cloud.Update(ctx, cr)
		return err
	}
	return h.cloud.DeleteAndArchive(ctx, cr, now)
}

// refreshSandboxRow reads the sandbox before its row ends, so billing sees RUNNING + runningSince and not the PENDING
// payload of the create. A sandbox already gone ends the way the sync ends it (sandbox.MarkVanished); on any other
// read error the row keeps what it knew.
func refreshSandboxRow(ctx context.Context, ss *sandbox.Service, projectID string, cr *cloud.CloudResource, now time.Time) {
	live, err := ss.GetSandbox(ctx, projectID, cr.ExternalID)
	switch {
	case err == nil:
		cr.Data = live
	case errors.Is(err, sandbox.ErrNotFound):
		sandbox.MarkVanished(cr, now)
	}
}

// sandboxAction handles SANDBOX actions. Returns false when the action is not a sandbox action
// (the caller falls through to its generic handling).
//
//	SET_TIMEOUT {timeoutSeconds}: shutdown moves to now+timeoutSeconds (keepalive or shorten)
//	SET_NETWORK {network: {allowInternet?, allowOut?, denyOut?}}: replaces the outbound rules of a running
//	                              sandbox, the block a create takes; {} is the open internet
//	REFRESH {}:                   the live state of this sandbox
//	EXEC {command:[...] | cmd:"…", stdin?, timeoutSeconds?}: run one command, wait for it,
//	                              → {result: {stdout, stderr, exitCode, truncated}}
//	GET_LOGS {tailLines?}:        the newest lines of its output → {result: {logs}}
//	GET_ACCESS {}:                how to reach its ports through sandbox-proxy → {result: {domain, host,
//	                              trafficAccessToken?, envdAccessToken?}}, read from the live CR, never cached
//
// Like every other cloud action, the payload is wrapped in {result: …}. EXEC and SET_TIMEOUT add usage, so they pass
// the suspension and release gates; cloudAction's allow-list has already refused them for a DISABLED project, while
// GET_LOGS and GET_ACCESS (reads) and the delete stay open.
func (h *Handler) sandboxAction(w http.ResponseWriter, r *http.Request, proj *Project, es *externalservice.ExternalService, cr *cloud.CloudResource, action string, data map[string]any) bool {
	if !es.IsSandbox() {
		return false
	}
	switch action {
	case "SET_TIMEOUT", "EXEC":
		if err := h.sandboxUsageGate(r.Context(), proj, es); err != nil {
			h.sandboxFail(w, err)
			return true
		}
	}
	// The rules are read before anything is asked of the cluster. A SET_NETWORK that names no network is refused:
	// "nothing given" must never be read as "open the internet".
	var network *sandbox.Network
	if action == "SET_NETWORK" {
		if _, ok := data["network"].(map[string]any); !ok {
			h.fail(w, httpx.BadRequest("SET_NETWORK needs data.network: {allowInternet, allowOut, denyOut}; an empty object is the open internet"))
			return true
		}
		n, err := sandbox.NetworkFromData(data["network"])
		if err == nil {
			err = n.Validate()
		}
		if err != nil {
			h.fail(w, httpx.BadRequest(err.Error()))
			return true
		}
		network = n
	}
	switch action {
	case "SET_TIMEOUT", "REFRESH", "SET_NETWORK":
	case "EXEC":
		h.sandboxExec(w, r, proj, es, cr, data)
		return true
	case "GET_LOGS":
		h.sandboxLogs(w, r, proj, es, cr, data)
		return true
	case "GET_ACCESS":
		h.sandboxAccess(w, r, proj, es, cr)
		return true
	default:
		h.fail(w, httpx.BadRequest("unknown sandbox action "+action))
		return true
	}
	ss, ok := h.sandboxService(w, es)
	if !ok {
		return true
	}
	var (
		live map[string]any
		err  error
	)
	switch action {
	case "SET_TIMEOUT":
		live, err = ss.SetTimeout(r.Context(), proj.ID, cr.ExternalID, intAny(data["timeoutSeconds"]))
	case "SET_NETWORK":
		if err = ss.SetNetwork(r.Context(), proj.ID, cr.ExternalID, network); err == nil {
			live, err = ss.GetSandbox(r.Context(), proj.ID, cr.ExternalID)
		}
	default:
		live, err = ss.GetSandbox(r.Context(), proj.ID, cr.ExternalID)
	}
	if errors.Is(err, sandbox.ErrBadTimeout) {
		h.fail(w, httpx.BadRequest(err.Error()))
		return true
	}
	if err != nil {
		h.sandboxFail(w, err)
		return true
	}
	cr.Data = live
	now := time.Now().UTC()
	cr.UpdatedAt = &now
	if _, err := h.cloud.Update(r.Context(), cr); err != nil {
		slog.Warn("sandbox: cache update after action", "sandbox", cr.ExternalID, "err", err)
	}
	httpx.OK(w, map[string]any{"result": *cr})
	return true
}

// sandboxExec runs one command in the sandbox (EXEC action). `cmd` is a shell string run with
// sh -c; `command` is an argv array run as-is. The output is returned, never stored.
func (h *Handler) sandboxExec(w http.ResponseWriter, r *http.Request, proj *Project, es *externalservice.ExternalService, cr *cloud.CloudResource, data map[string]any) {
	ss, ok := h.sandboxService(w, es)
	if !ok {
		return
	}
	var argv []string
	if raw, ok := data["command"].([]any); ok {
		for _, a := range raw {
			s, ok := a.(string)
			if !ok {
				h.fail(w, httpx.BadRequest("command must be an array of strings"))
				return
			}
			argv = append(argv, s)
		}
	}
	if c, _ := data["cmd"].(string); c != "" {
		if len(argv) > 0 {
			h.fail(w, httpx.BadRequest("pass either cmd or command, not both"))
			return
		}
		argv = []string{"sh", "-c", c}
	}
	var stdin []byte
	if in, ok := data["stdin"].(string); ok {
		stdin = []byte(in)
	}
	timeout := time.Duration(intAny(data["timeoutSeconds"])) * time.Second
	var res *kamajik8s.ExecResult
	var err error
	execFn := func() error {
		if h.loadPaused(r.Context(), proj.ID, cr.ExternalID) != nil {
			return errSandboxBusy
		}
		var e error
		res, e = ss.Exec(r.Context(), proj.ID, cr.ExternalID, argv, stdin, timeout)
		return e
	}
	if h.sbSafety == nil {
		err = execFn()
	} else {
		_, err = h.sbSafety.DB().WithAdvisoryLock(r.Context(), "sandbox-capture:"+es.ID+":"+proj.ID+":"+cr.ExternalID, false, execFn)
	}
	switch {
	case errors.Is(err, sandbox.ErrBadExec):
		h.fail(w, httpx.BadRequest(err.Error()))
	case errors.Is(err, sandbox.ErrNotRunning):
		httpx.Err(w, http.StatusConflict, http.StatusConflict, err.Error())
	case errors.Is(err, sandbox.ErrExecNotRun):
		httpx.Err(w, http.StatusServiceUnavailable, http.StatusServiceUnavailable, err.Error())
	case errors.Is(err, context.DeadlineExceeded):
		he := httpx.NewError(http.StatusGatewayTimeout, http.StatusGatewayTimeout, "command did not finish within its timeout")
		if res != nil { // killed at its timeout: what it wrote until then
			he = he.WithDetails(map[string]any{"stdout": res.Stdout, "stderr": res.Stderr, "truncated": res.Truncated})
		}
		h.fail(w, he)
	case err != nil:
		h.sandboxFail(w, err)
	default:
		// The exec ran, so the sandbox is Ready: record it now (runningSince) rather than at the next read.
		if live, err := ss.GetSandbox(r.Context(), proj.ID, cr.ExternalID); err == nil {
			now := time.Now().UTC()
			cr.Data, cr.UpdatedAt = live, &now
			if _, err := h.cloud.Update(r.Context(), cr); err != nil {
				slog.Warn("sandbox: cache update after exec", "sandbox", cr.ExternalID, "err", err)
			}
		}
		httpx.OK(w, map[string]any{"result": *res})
	}
}

// maxLogLines caps GET_LOGS.
const maxLogLines = 2000

// sandboxLogs answers GET_LOGS: the newest tailLines (default 200) of the sandbox's output.
func (h *Handler) sandboxLogs(w http.ResponseWriter, r *http.Request, proj *Project, es *externalservice.ExternalService, cr *cloud.CloudResource, data map[string]any) {
	ss, ok := h.sandboxService(w, es)
	if !ok {
		return
	}
	n := intAny(data["tailLines"])
	if n <= 0 {
		n = 200
	}
	logs, err := ss.Logs(r.Context(), proj.ID, cr.ExternalID, min(n, maxLogLines))
	if err != nil {
		h.sandboxFail(w, err)
		return
	}
	httpx.OK(w, map[string]any{"result": map[string]any{"logs": logs}})
}

// sandboxAccess answers GET_ACCESS. A port's host is <port>-<id>.<domain>; a sandbox created with allowPublicTraffic
// false wants trafficAccessToken in the e2b-traffic-access-token header on every port but envd's.
func (h *Handler) sandboxAccess(w http.ResponseWriter, r *http.Request, proj *Project, es *externalservice.ExternalService, cr *cloud.CloudResource) {
	ss, ok := h.sandboxService(w, es)
	if !ok {
		return
	}
	domain := ss.Config().Domain
	if domain == "" {
		h.fail(w, httpx.NewError(http.StatusConflict, http.StatusConflict, "This location does not publish sandbox ports"))
		return
	}
	a, err := ss.AccessFor(r.Context(), proj.ID, cr.ExternalID)
	if err != nil {
		h.sandboxFail(w, err)
		return
	}
	res := map[string]any{"domain": domain, "host": "{port}-" + cr.ExternalID + "." + domain}
	if a.TrafficAccessToken != "" {
		res["trafficAccessToken"] = a.TrafficAccessToken
	}
	if a.EnvdAccessToken != "" {
		res["envdAccessToken"] = a.EnvdAccessToken
	}
	httpx.OK(w, map[string]any{"result": res})
}

// DeleteProjectSandboxes deletes every live sandbox of the project on each of its sandbox providers (D9: a billing
// suspension ends sandboxes; nothing else is kept, since a sandbox is disposable). Each one's row is ended at the
// delete so billing stops there. A sandbox the cluster lists with no row yet is deleted too. Returns how many went;
// the first error is returned after trying the rest, so the walk's next pass retries what failed.
func (h *Handler) DeleteProjectSandboxes(ctx context.Context, p *Project) (int, error) {
	if h.sandboxFor == nil {
		return 0, nil
	}
	n := 0
	var first error
	keep := func(err error) {
		if err != nil && first == nil {
			first = err
		}
	}
	for _, svcID := range p.ServiceIDs() {
		es, err := h.esSvc.Get(ctx, svcID)
		if err != nil || es == nil || !es.IsSandbox() {
			continue
		}
		if since, off := es.SandboxOffSince(); off {
			// No placement: nothing runs and nothing is asked. The rows still end here, for the reason below.
			keep(h.endSandboxRowsOff(ctx, es.ID, p.ID, since))
			continue
		}
		ss, err := h.sandboxFor(es)
		if err != nil {
			keep(err)
			continue
		}
		live, err := ss.ListSandboxes(ctx, p.ID)
		if err != nil {
			keep(err)
			continue
		}
		rows, err := h.cloud.FindByServiceProjectAndType(ctx, svcID, p.ID, cloud.TypeSandbox)
		if err != nil {
			keep(err)
			continue
		}
		// Every row ends, also one whose sandbox is already gone: a DISABLED project is not synced, so nothing else
		// would end it before a resume, and its end must not become the resume.
		for i := range rows {
			id := rows[i].ExternalID
			if err := h.sandboxDelete(ctx, es, p, &rows[i]); err != nil {
				keep(fmt.Errorf("sandbox %s: %w", id, err))
				delete(live, id)
				continue
			}
			if _, ok := live[id]; ok {
				n++
				delete(live, id)
			}
		}
		for id := range live { // on the cluster with no row yet
			if err := ss.DeleteSandbox(ctx, p.ID, id); err != nil {
				keep(fmt.Errorf("sandbox %s: %w", id, err))
				continue
			}
			n++
		}
	}
	return n, first
}

// endSandboxRowsOff ends and archives the project's SANDBOX rows on a sandbox provider with no placement
// (externalservice.SandboxOffSince), without a call to any cluster.
func (h *Handler) endSandboxRowsOff(ctx context.Context, serviceID, projectID string, since time.Time) error {
	rows, err := h.cloud.FindByServiceProjectAndType(ctx, serviceID, projectID, cloud.TypeSandbox)
	if err != nil {
		return err
	}
	_, err = sandbox.EndRowsOff(ctx, h.cloud, rows, since, time.Now().UTC())
	return err
}

// teardownSandboxes is the project-deletion leg for sandboxes: every SANDBOX row's sandbox is deleted and its row ended
// and archived, then each sandbox provider's project namespace goes (it cascades anything the rows missed). It returns
// the rows of other kinds, and whether anything is left to retry.
//
// A provider with no placement (sandboxes switched off: externalservice.SandboxOffSince) holds nothing on a cluster:
// its rows are ended and archived and no cluster is asked, so the project can be deleted. Any other provider is
// asked, and one whose cluster answers 401, 403 or not at all keeps the leg failing with that error: the namespace
// may still run the tenant's code, and a project is not called deleted over it (v0.12.0-rc.2, drill E5-A: the off left
// the provider its dead identity, and no project attached to it could be deleted any more).
func (h *Handler) teardownSandboxes(ctx context.Context, p *Project, rows []cloud.CloudResource) ([]cloud.CloudResource, bool) {
	var left []cloud.CloudResource
	failed := false
	now := time.Now().UTC()
	for i := range rows {
		res := &rows[i]
		if res.Type == cloud.TypeSandboxSnapshot { // its storage ends here; the snapshot goes with teardownTemplates
			if err := h.cloud.DeleteAndArchive(ctx, res, now); err != nil {
				slog.Error("teardown: archive snapshot row", "project", p.ID, "snapshot", res.ExternalID, "err", err)
				left, failed = append(left, *res), true
			}
			continue
		}
		if res.Type != cloud.TypeSandbox {
			left = append(left, *res)
			continue
		}
		es, err := h.esSvc.Get(ctx, res.ServiceID)
		if err != nil || es == nil || !es.IsSandbox() || h.sandboxFor == nil {
			left = append(left, *res)
			continue
		}
		if since, off := es.SandboxOffSince(); off {
			if _, err := sandbox.EndRowsOff(ctx, h.cloud, rows[i:i+1], since, now); err != nil {
				slog.Error("teardown: archive sandbox row", "project", p.ID, "sandbox", res.ExternalID, "err", err)
				left, failed = append(left, *res), true
			}
			continue
		}
		ss, err := h.sandboxFor(es)
		if err == nil && res.Data["status"] != sandbox.StatusDeleted {
			refreshSandboxRow(ctx, ss, p.ID, res, now)
			if res.Data["kind"] == "build" { // a template build's pod, in sbx-build
				err = ss.DeleteBuild(ctx, strings.TrimPrefix(res.ExternalID, "build-"))
			} else {
				err = ss.DeleteSandbox(ctx, p.ID, res.ExternalID)
			}
		}
		if err != nil {
			slog.Error("teardown: delete sandbox", "project", p.ID, "sandbox", res.ExternalID, "err", err)
			left, failed = append(left, *res), true
			continue
		}
		if res.Data["status"] != sandbox.StatusDeleted {
			res.Data = sandbox.MarkDeleted(res.Data, now)
		}
		if err := h.cloud.DeleteAndArchive(ctx, res, now); err != nil {
			slog.Error("teardown: archive sandbox row", "project", p.ID, "sandbox", res.ExternalID, "err", err)
			left, failed = append(left, *res), true
		}
	}
	for _, svcID := range p.ServiceIDs() {
		es, err := h.esSvc.Get(ctx, svcID)
		if err != nil || es == nil || !es.IsSandbox() {
			continue
		}
		if _, off := es.SandboxOffSince(); off {
			// No cluster holds a namespace of this provider. Paused sandboxes are records of the portal's alone.
			if err := h.deleteProjectPaused(ctx, p.ID, svcID); err != nil {
				slog.Error("teardown: delete paused sandbox records", "project", p.ID, "serviceId", svcID, "err", err)
				failed = true
			}
			continue
		}
		if h.sandboxFor == nil {
			failed = true
			continue
		}
		ss, err := h.sandboxFor(es)
		if err == nil {
			err = ss.DeleteProjectNamespace(ctx, p.ID)
		}
		if err == nil {
			err = h.teardownTemplates(ctx, ss, p.ID) // custom templates and snapshots, paused sandboxes' ones too
		}
		if err == nil {
			err = h.deleteProjectPaused(ctx, p.ID, svcID)
		}
		if err != nil {
			slog.Error("teardown: delete sandbox namespace and templates", "project", p.ID, "serviceId", svcID, "err", err)
			failed = true
		}
	}
	return left, failed
}

// teardownTemplates removes the project's custom templates: their build pods, contexts and records, then the
// project's images in the template registry (the prune never touches them: it treats a repo of an unknown project as
// another portal's).
func (h *Handler) teardownTemplates(ctx context.Context, ss *sandbox.Service, projectID string) error {
	if h.sbTemplates == nil {
		return nil
	}
	var ts []sandboxTemplateDoc
	if err := h.sbTemplates.Find(ctx, pgdoc.M{"projectId": projectID}, &ts); err != nil {
		return err
	}
	var errs []error
	for i := range ts {
		errs = append(errs, h.deleteTemplate(ctx, ss, &ts[i]))
	}
	errs = append(errs, deleteProjectImages(ctx, ss.Config(), projectID))
	return errors.Join(errs...)
}

// sandboxServiceOf returns the id of the project's first sandbox service ("" if none), a live one before a DISABLED
// one. A SANDBOX create that names no service goes there instead of the project's default (Proxmox) one, so API and
// MCP callers do not have to look the id up. A DISABLED one still counts, so its create is refused as unavailable
// (503) rather than handed to Proxmox, which answers that it cannot run sandboxes at all.
func (h *Handler) sandboxServiceOf(ctx context.Context, p *Project) string {
	disabled := ""
	for _, id := range p.ServiceIDs() {
		es, err := h.esSvc.Get(ctx, id)
		if err != nil || es == nil || !es.IsSandbox() {
			continue
		}
		if !es.IsDisabled() {
			return id
		}
		if disabled == "" {
			disabled = id
		}
	}
	return disabled
}

// refreshSandboxes live-reconciles the project's SANDBOX cache off the sandbox cluster: the
// client list's read-through (a sandbox becomes RUNNING seconds after create; the 15-minute sync
// is far too stale). Best-effort.
func (h *Handler) refreshSandboxes(ctx context.Context, p *Project) {
	if h.sandboxFor == nil {
		return
	}
	for _, svcID := range p.ServiceIDs() {
		es, err := h.esSvc.Get(ctx, svcID)
		if err != nil || es == nil || !es.IsSandbox() {
			continue
		}
		ss, err := h.sandboxFor(es)
		if err != nil {
			continue
		}
		if _, err := providers.Reconcile(ctx, ss.SyncProvider(es.SandboxRegion(), p.ID), h.cloud, es.ID, time.Now().UTC()); err != nil {
			slog.Warn("sandbox: live list refresh", "project", p.ID, "service", svcID, "err", err)
		}
	}
}
