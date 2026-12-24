package admin

// platform_sandbox.go — what a platform run writes on its Proxmox provider for the sandbox machines, and the two
// refusals that belong to a platform's sandbox provider (docs/managed-services.md, Sandboxes).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
	"github.com/mutex-solutions/proxcloud/internal/platform/pricing"
	"github.com/mutex-solutions/proxcloud/internal/platformlife"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
)

// PlatformSandboxSite writes the sandbox settings of an installation on its Proxmox provider row, in one write:
// config.network.sandboxCidrs (the one range), config.sandbox (the block the provider sync fences by) and, when the
// run has it, secret.sandboxKubeconfig, sealed. A nil site.Config takes all three away again.
//
// One provider fences one sandbox pool and one sandbox network. A block that is not this installation's (the
// installer's sandbox cluster has none of the marker; another installation has its own) is never overwritten, and a
// sandbox network other than the installation's range is never dropped: a write over either answers
// platformlife.ErrProviderConflict and leaves the row as it was, and a removal takes away only what is the
// installation's own.
//
// A site with ReservedMemory writes config.reservedPlatformMemory and nothing of the sandboxes.
func (h *Handler) PlatformSandboxSite(ctx context.Context, in *platformlife.Installation, site *platformlife.SandboxSite) error {
	return h.repo.db.WithTx(ctx, func(ctx context.Context) error {
		if err := h.repo.db.LockXact(ctx, "platform-run:"+in.ID); err != nil {
			return err
		}
		// Locked: an operator's save of the provider in between would be taken back.
		var doc pgdoc.M
		found, err := h.repo.c(externalServiceCollection).GetForUpdate(ctx, in.ServiceID, &doc)
		if err != nil {
			return err
		}
		if !found {
			return serviceNotFoundErr(in.ServiceID)
		}
		changed, err := applySandboxSite(doc, in.ID, site, func(secret pgdoc.M, value string) { setSecretLeaf(h, secret, "sandboxKubeconfig", value) })
		if err != nil || !changed {
			return err
		}
		return h.repo.ReplaceDoc(ctx, externalServiceCollection, in.ServiceID, doc)
	})
}

// PlatformSandboxOff takes the identity of an installation's sandbox provider away and marks the row as having no
// placement since at (platformlife.SandboxProviderOff), under the installation's run lock, as PlatformRegister gives
// both back. The run calls it when the last sandbox machine is gone. A row that says so already is not written, and an
// installation without a sandbox provider has none. It answers the ids of the rows it wrote.
func (h *Handler) PlatformSandboxOff(ctx context.Context, installationID string, at time.Time) (written []string, err error) {
	err = h.repo.db.WithTx(ctx, func(ctx context.Context) error {
		if err := h.repo.db.LockXact(ctx, "platform-run:"+installationID); err != nil {
			return err
		}
		rows, err := h.repo.ListRaw(ctx, externalServiceCollection)
		if err != nil {
			return err
		}
		for _, row := range rows {
			cfg, _ := row["config"].(map[string]any)
			if cfg[platformlife.ProviderMarker] != installationID || !platformlife.SandboxProviderOff(row, at) {
				continue
			}
			id, _ := row["_id"].(string)
			if err := h.repo.ReplaceDoc(ctx, externalServiceCollection, id, row); err != nil {
				return err
			}
			written = append(written, id)
		}
		return nil
	})
	return written, err
}

// PlatformSandboxOffRun is PlatformSandboxOff as the run's hook (platformlife.Runner.SandboxOff).
func (h *Handler) PlatformSandboxOffRun(ctx context.Context, installationID string, at time.Time) error {
	_, err := h.PlatformSandboxOff(ctx, installationID, at)
	return err
}

// PlatformSandboxOffRepair runs once when the API starts, and makes good what v0.12.0-rc.2 left: its off took the
// sandbox machines away and kept the sandbox provider's kubeconfig, so every project attached to that provider failed
// its teardown with 401 from then on and its rows stayed. A DISABLED sandbox provider of an installation that records
// no built sandboxes (status.sandbox is empty: an off or a Remove ended, or the installation is gone) gets what the
// off writes now (PlatformSandboxOff), with the time of this start: the time of that off is not recorded anywhere. The
// next deletion sweep and the next sandbox read then end what was left, with nothing done by hand.
//
// A run records status.sandbox before it makes the first sandbox machine and takes it away after the last one is gone,
// and stores a kubeconfig only in between: a provider with built sandboxes is never touched here, and neither is one
// that is not DISABLED. Nor is a row that carries the mark already: an off of this release, or this pass, wrote it,
// and a kubeconfig that stands beside it was set by hand since, which is a placement (SandboxOffSince). Without that
// the pass would take such a kubeconfig away at every start and the rows of what runs on its cluster would be ended.
// It answers the ids of the rows it wrote.
// ponytail: once at the start; a pass that fails is logged and waits for the next start.
func (h *Handler) PlatformSandboxOffRepair(ctx context.Context) ([]string, error) {
	if h.platform == nil {
		return nil, nil
	}
	rows, err := h.repo.ListRaw(ctx, externalServiceCollection)
	if err != nil {
		return nil, err
	}
	var written []string
	for _, row := range rows {
		cfg, _ := row["config"].(map[string]any)
		installationID, _ := cfg[platformlife.ProviderMarker].(string)
		if cfg["provider"] != "sandbox" || installationID == "" || row["status"] != externalservice.StatusDisabled {
			continue
		}
		if sb, _ := cfg["sandbox"].(map[string]any); sb[externalservice.SandboxOffSinceKey] != nil {
			continue
		}
		in, err := h.platform.Get(ctx, installationID)
		if err != nil && !errors.Is(err, platformlife.ErrNotFound) {
			return written, err
		}
		if in != nil && in.Status.Sandbox != nil {
			continue
		}
		ids, err := h.PlatformSandboxOff(ctx, installationID, time.Now().UTC())
		if err != nil {
			return written, err
		}
		for _, id := range ids {
			slog.Info("platform: a sandbox provider of sandboxes that are switched off kept its identity; it is taken away and the provider has no placement now", "serviceId", id, "installation", installationID)
		}
		written = append(written, ids...)
	}
	return written, nil
}

// applySandboxSite makes the change on the provider document; changed is false when the document already says it.
func applySandboxSite(doc pgdoc.M, installationID string, site *platformlife.SandboxSite, seal func(secret pgdoc.M, value string)) (changed bool, err error) {
	cfg := ensureConfig(doc)
	if site.ReservedMemory != nil {
		const key = "reservedPlatformMemory"
		have, had := cfg[key]
		if len(site.ReservedMemory) == 0 {
			delete(cfg, key)
			return had, nil
		}
		cfg[key] = site.ReservedMemory
		return !sameJSONValue(have, site.ReservedMemory), nil
	}
	network := ensureMap(cfg, "network")
	var cidrs []string
	switch raw := network["sandboxCidrs"].(type) {
	case []any:
		for _, c := range raw {
			cidrs = append(cidrs, strings.TrimSpace(fmt.Sprint(c)))
		}
	case []string:
		cidrs = raw
	}
	have, _ := cfg["sandbox"].(map[string]any)
	owner, _ := have[platformlife.ProviderMarker].(string)
	secret := ensureMap(doc, "secret")
	if site.Config == nil {
		// Only what is this installation's goes: its own block with the kubeconfig that belongs to it, and its own
		// range. A block or a sandbox network of another owner stays, and is no reason to stop a Remove.
		if have != nil && owner == installationID {
			delete(cfg, "sandbox")
			delete(secret, "sandboxKubeconfig")
			changed = true
		}
		if kept := slices.DeleteFunc(slices.Clone(cidrs), func(c string) bool { return c == site.Range }); len(kept) != len(cidrs) {
			changed = true
			if network["sandboxCidrs"] = kept; len(kept) == 0 {
				delete(network, "sandboxCidrs")
			}
		}
		return changed, nil
	}
	// Any block that is not this installation's, also one without a pool (inert for the sync, and still someone's
	// settings: a registry, an entry appliance): never overwritten.
	if len(have) > 0 && owner != installationID {
		pool, _ := have["pool"].(string)
		return false, fmt.Errorf("%w: the provider's config.sandbox (pool %q) is not installation %s's. One provider fences one sandbox pool: remove that sandbox cluster and its config.sandbox first",
			platformlife.ErrProviderConflict, pool, installationID)
	}
	if others := slices.DeleteFunc(slices.Clone(cidrs), func(c string) bool { return c == site.Range }); len(others) > 0 {
		return false, fmt.Errorf("%w: the provider names the sandbox network %s (config.network.sandboxCidrs), which is not installation %s's range %s. One provider fences one sandbox network",
			platformlife.ErrProviderConflict, strings.Join(others, ", "), installationID, site.Range)
	}
	if !sameJSONValue(have, site.Config) || !slices.Equal(cidrs, []string{site.Range}) {
		cfg["sandbox"], network["sandboxCidrs"], changed = site.Config, []any{site.Range}, true
	}
	if site.Kubeconfig != "" {
		// Sealed with a fresh nonce each time, so the stored text never compares: written whenever the run holds it.
		seal(secret, site.Kubeconfig)
		changed = true
	}
	return changed, nil
}

// sameJSONValue compares two values as the store would hold them (a map's keys in order, 20 and 20.0 alike).
func sameJSONValue(a, b any) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return string(x) == string(y)
}

// sandboxNeedsScheduler refuses a platform's sandbox provider "live" while the job scheduler is off. The sync that
// fences a sandbox machine, takes its unsecured taint off and puts it back on a machine that lost its fence runs on
// the scheduler, as do the minutely sandbox read and the abuse check; one operator sync fences once and nothing
// watches afterwards. The installer's sandbox providers are not asked: their sites decide the scheduler themselves.
func (h *Handler) sandboxNeedsScheduler(doc pgdoc.M) *httpx.HTTPError {
	cfg, _ := doc["config"].(map[string]any)
	if marker, _ := cfg[platformlife.ProviderMarker].(string); marker == "" || h.jobsScheduler {
		return nil
	}
	return httpx.NewError(http.StatusConflict, http.StatusConflict,
		"This sandbox provider cannot go live while the job scheduler is off: the provider sync that fences each sandbox machine and keeps watching its firewall, the minutely sandbox read "+
			"and the abuse check all run on it. Turn the scheduler on (./proxcloud-up.sh install --scheduler, or PROXCLOUD_JOBS_SCHEDULER_ENABLED=true), then set the provider live. "+
			"The same switch starts charging usage.")
}

// sandboxUnpricedNote is what the refusal says while no price rule prices sandbox minutes.
const sandboxUnpricedNote = "No enabled public price plan that bills this provider has a rule for sandbox minutes (resource type sandbox), so every sandbox minute would be charged nothing. " +
	"The Platform setup defaults add no sandbox rule. Add one under System, Price plans (docs/pricing-rate-card.md lists the default plan's rates per vCPU and per GB per minute), " +
	"or a rule at 0 to give sandbox minutes away knowingly, then set the provider live."

// sandboxUnpriced is why a platform's sandbox provider may not be live for its prices: "" while a rule prices sandbox
// minutes, sandboxUnpricedNote otherwise. The charge rates a resource that matches no rule as nothing and says
// nothing (unpricedflavors.go), and the default price plan of the Platform setup defaults has no sandbox rule
// (defaultRuleTypes), so without this a site would give sandbox minutes away without knowing. Like the unpriced
// flavors guard it reads the enabled public plans that cover the provider, on any time unit; a plan scoped to single
// billing profiles is not counted. A plan store that cannot be read counts as no rule. The installer's sandbox
// providers are not asked: their sites went live before this check and are left as they are.
func (h *Handler) sandboxUnpriced(ctx context.Context, doc pgdoc.M) string {
	cfg, _ := doc["config"].(map[string]any)
	if marker, _ := cfg[platformlife.ProviderMarker].(string); marker == "" {
		return ""
	}
	if h.pricing == nil {
		return sandboxUnpricedNote
	}
	id, _ := doc["_id"].(string)
	plans := pricing.SelectPricePlansForService(h.pricing.PlanSource(ctx), nil, true, id)
	for _, tu := range pricePlanTimeUnits {
		if slices.ContainsFunc(pricing.ApplicableRules(plans, h.pricing.RuleSource(ctx), tu), func(r pricing.PricePlanRule) bool {
			return strings.EqualFold(r.ResourceType, "sandbox")
		}) {
			return ""
		}
	}
	return sandboxUnpricedNote
}

// sandboxOffRefused is why an update may not switch off the sandboxes a run built: their provider is live.
func (h *Handler) sandboxOffRefused(ctx context.Context, old, next *platformlife.Installation) string {
	id, off := platformlife.SandboxSwitchedOff(old, next)
	if !off || id == "" || h.esSvc == nil {
		return ""
	}
	es, err := h.esSvc.Get(ctx, id)
	if err != nil || es == nil || !es.IsSandbox() {
		return ""
	}
	return platformlife.SandboxOffBlocked(es)
}

// SetPlatformFunctions gives the handler what it needs of the portal's functions: exist reports whether a sandbox
// provider holds a function record, which "functions off" is refused by (nil, the default: functions a run built are
// not switched off at all); forget drops the function wake tokens this process keeps in memory, after a run stored a
// new one (nil: the proxy routes take a new token once their copy is older than its few seconds).
func (h *Handler) SetPlatformFunctions(exist func(ctx context.Context, providerID string) (bool, error), forget func()) {
	h.platformFunctionsExist, h.platformForgetFunctionTokens = exist, forget
}

// SetRegistryFunctions wires the read of the functions whose image lies in a registry, by its host.
func (h *Handler) SetRegistryFunctions(read func(ctx context.Context, host string) ([]string, error)) {
	h.registryFunctions = read
}

// namesRegistryFunctions adds to the refusal of a Remove that would delete the registry's images which functions run one
// of them. Every other error is answered as it is.
func (h *Handler) namesRegistryFunctions(ctx context.Context, id string, err error) error {
	if !errors.Is(err, platformlife.ErrRegistryPreserved) || h.registryFunctions == nil {
		return err
	}
	in, gerr := h.platform.Get(ctx, id)
	if gerr != nil || in.Status.Registry == nil {
		return err
	}
	const most = 20
	names, ferr := h.registryFunctions(ctx, in.Status.Registry.Host)
	switch {
	case ferr != nil:
		return fmt.Errorf("%w. Which functions run its images could not be read: %v", err, ferr)
	case len(names) == 0:
		return fmt.Errorf("%w. No function runs one of its images", err)
	case len(names) > most:
		return fmt.Errorf("%w. %d functions run its images: %s and %d more", err, len(names), strings.Join(names[:most], ", "), len(names)-most)
	}
	return fmt.Errorf("%w. These functions run its images: %s", err, strings.Join(names, ", "))
}

// functionsOffRefused is why an update may not take the functions a run built away from sandboxes that stay: their
// provider's functions block is on, or it still holds a function record (a run refuses both too: they may change
// after this save), or nothing here can say whether it does. code is the answer's: functions_block_on for the first,
// functions_exist for the others.
func (h *Handler) functionsOffRefused(ctx context.Context, old, next *platformlife.Installation) (code, why string) {
	id, off := platformlife.FunctionsSwitchedOff(old, next)
	if !off || id == "" {
		return "", ""
	}
	const exist = "functions_exist"
	if h.esSvc != nil {
		es, err := h.esSvc.Get(ctx, id)
		if err != nil {
			return exist, "The sandbox provider could not be read: " + err.Error()
		}
		if why := platformlife.FunctionsBlockOn(es); why != "" {
			return "functions_block_on", why
		}
	}
	if h.platformFunctionsExist == nil {
		return exist, "This build cannot read the function records of the sandbox provider, so it does not switch functions off."
	}
	if found, err := h.platformFunctionsExist(ctx, id); err != nil {
		return exist, "The function records of the sandbox provider could not be read: " + err.Error()
	} else if found {
		return exist, platformlife.FunctionsOffBlocked
	}
	return "", ""
}

// PlatformFunctionWakeToken stores the wake token of functions a platform run minted as secret.functionWakeToken of
// the installation's sandbox provider, sealed; "" takes it away. It is the bearer sandbox-proxy sends to the portal's
// function routes. secret.proxyWakeToken, the sandbox wake token, is not this token and is never written here: it
// staying empty is what keeps autoResume refused on a platform's sandbox provider. A row that is not the installation's
// sandbox provider answers platformlife.ErrProviderConflict and stays as it was. Taking the token away from a row that
// is gone, or is not the installation's, is no error: there is nothing of the installation's to take, and a Remove
// must still end.
func (h *Handler) PlatformFunctionWakeToken(ctx context.Context, in *platformlife.Installation, providerID, token string) error {
	err := h.repo.db.WithTx(ctx, func(ctx context.Context) error {
		if err := h.repo.db.LockXact(ctx, "platform-run:"+in.ID); err != nil {
			return err
		}
		doc, err := h.repo.FindDoc(ctx, externalServiceCollection, providerID)
		if err != nil {
			return err
		}
		switch {
		case doc == nil && token == "":
			return nil
		case doc == nil:
			return serviceNotFoundErr(providerID)
		case !setFunctionWakeToken(doc, in.ID, token, func(secret pgdoc.M, value string) { setSecretLeaf(h, secret, "functionWakeToken", value) }):
			if token == "" {
				return nil
			}
			return fmt.Errorf("%w: provider %s is not the sandbox provider of installation %s", platformlife.ErrProviderConflict, providerID, in.ID)
		}
		return h.repo.ReplaceDoc(ctx, externalServiceCollection, providerID, doc)
	})
	// This replica's proxy routes read the providers again at their next call (finding 2 of the review of #518); the
	// other replicas' copies are at most a few seconds old.
	if err == nil && h.platformForgetFunctionTokens != nil {
		h.platformForgetFunctionTokens()
	}
	return err
}

// setFunctionWakeToken makes the change on the provider document; false when the row is not the installation's
// sandbox provider, and nothing was changed.
func setFunctionWakeToken(doc pgdoc.M, installationID, token string, seal func(secret pgdoc.M, value string)) bool {
	cfg, _ := doc["config"].(map[string]any)
	if cfg["provider"] != "sandbox" || cfg[platformlife.ProviderMarker] != installationID {
		return false
	}
	secret := ensureMap(doc, "secret")
	if token == "" {
		delete(secret, "functionWakeToken")
	} else {
		seal(secret, token)
	}
	return true
}

// defaultPortalURL gives functions and a registry that name no portal URL the API's own (PROXCLOUD_SELF_API_BASE_URL). It is stored
// with the settings, so the plan and the record name what sandbox-proxy is given; Validate refuses the block when
// neither is set, and a URL the proxy cannot use (plain http, or a name with placement separate) as it would any other.
func defaultPortalURL(spec *platformlife.Spec, self string) {
	if sb := spec.Sandbox; sb != nil && sb.Functions != nil && sb.Functions.Enabled && sb.Functions.PortalURL == "" {
		sb.Functions.PortalURL = self
	}
	if r := spec.Registry; r != nil && r.Enabled && r.PortalURL == "" {
		r.PortalURL = self
	}
}
