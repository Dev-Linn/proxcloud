package platformlife

// registry_run.go — what a run does for spec.registry (the rules and the renders are in registry.go).
//
// Stage workload-platform: before the waves the keys, the record that a run took the registry on, its namespace and what
// its certificate needs; after them the record of what runs. Stage register: once the registry answers the portal, its
// provider, the attach choice, and only where functions are on the opening in the firewall of the sandbox machines.
//
// The certificate is cert-manager's (the chart renders Issuer and Certificate, the run writes the solver's token) or the
// operator's (the run writes the Secret). ArgoCD never prunes a component with a volume, so on a change to the operator's
// the two objects stay, cert-manager writes over the uploaded certificate and the Application does not become Synced: the
// run deletes them itself, once the Application no longer renders them.

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/cloud/kamajik8s"
)

const (
	registryApp = ClusterName + "-" + FeatureRegistry
	// registryFence is the time stage register gets when it opens the sandbox machines' firewall: the pass waits for a
	// provider sync that runs, which may take 14 minutes.
	registryFence = 20 * time.Minute
)

// registryOn reports that this run builds or keeps the registry.
func (x *acq) registryOn() bool {
	return x.in.Spec.Registry.enabled() && x.bom.Feature(FeatureRegistry) != nil
}

// registryKeys makes the signing key and the pull key once, before the Applications render: the chart needs the public
// half. No call to a cluster.
func (x *acq) registryKeys(ctx context.Context) error {
	if !x.registryOn() || x.sec.Registry != nil && x.sec.Registry.SigningKey != "" && x.sec.Registry.PullKey != "" {
		return nil
	}
	keys, err := newRegistryKeys(x.sec.Registry)
	if err != nil {
		return permanent(CodeComponentUnhealthy, "The registry's keys could not be generated: no random bytes.")
	}
	// Only what is missing: a Cloudflare token stored since this run read the secrets stays.
	return x.save(ctx, func(_ *Run, _ *Installation, sec *Secrets) {
		if sec.Registry == nil {
			sec.Registry = &RegistrySecrets{}
		}
		sec.Registry.SigningKey, sec.Registry.PullKey = cmp.Or(sec.Registry.SigningKey, keys.SigningKey), cmp.Or(sec.Registry.PullKey, keys.PullKey)
	})
}

// registryPrepare runs before the waves. The record comes before the first object: what is on the cluster without it is
// not the platform's, and ArgoCD would overwrite it.
func (x *acq) registryPrepare(ctx context.Context, seed, wl *kamajik8s.Client) error {
	if !x.registryOn() {
		return nil
	}
	r := x.in.Spec.Registry
	if !x.in.Status.Registry.registered() {
		svcs, err := wl.ListServicesAllNamespaces(ctx)
		if err != nil {
			return classify(CodeWorkloadUnreachable, err)
		}
		if holders := x.in.registryHolders(svcs); len(holders) > 0 {
			return permanent(CodePreflightFailed, "%s", registryHeld(r.Address, holders))
		}
	}
	if x.in.Status.Registry == nil {
		if why, err := registryInTheWay(ctx, wl); err != nil {
			return classify(CodeWorkloadUnreachable, err)
		} else if why != "" {
			return permanent(CodeComponentUnhealthy, "%s", why)
		}
		took := x.in.registryWanted()
		took.Applied, took.QuotaGiB = false, 0
		if err := x.save(ctx, func(_ *Run, in *Installation, _ *Secrets) { in.Status.Registry = &took }); err != nil {
			return err
		}
	}
	if err := wl.EnsureNamespace(ctx, FeatureRegistry, map[string]string{"app.kubernetes.io/managed-by": ManagedBy}, nil); err != nil {
		return classify(CodeWorkloadUnreachable, err)
	}
	if err := x.registryResize(ctx, seed, wl); err != nil {
		return err
	}
	return x.registryCertificate(ctx, seed, wl)
}

// registryResize follows a size that was changed while no volume was there (registryFixed). The size of a claim that waits
// for its volume cannot be changed: the run deletes it, which holds nothing yet, once the Application asks for the new
// size, and ArgoCD makes it again.
func (x *acq) registryResize(ctx context.Context, seed, wl *kamajik8s.Client) error {
	built, size := x.in.Status.Registry.SizeGiB, x.in.Spec.Registry.SizeGiB
	if built == size {
		return nil
	}
	claim, err := wl.GetCore(ctx, "persistentvolumeclaims", FeatureRegistry, registryClaim)
	if err != nil {
		return classify(CodeWorkloadUnreachable, err)
	}
	if claim != nil && !storeQuantity(str(claim, "spec", "resources", "requests", "storage"), size) {
		if str(claim, "spec", "volumeName") != "" { // it came between the save and this run
			return permanent(CodeComponentUnhealthy, "The registry's volume is there with %d GiB, and this release does not change its size: set spec.registry.sizeGiB back to %d and apply again.", built, built)
		}
		app, err := seed.GetApplication(ctx, argoNamespace, registryApp)
		if err != nil {
			return classify(CodeSeedAPIUnreachable, err)
		}
		if asked, _ := dig(app, "spec", "source", "helm", "valuesObject", "storage", "sizeGiB").(float64); int(asked) != size {
			return nil // ArgoCD would make the old one again: the registry's wave changes the Application, and the next look comes back here
		}
		if err := x.check(ctx); err != nil {
			return err
		}
		if err := wl.DeleteCoreUID(ctx, "persistentvolumeclaims", FeatureRegistry, registryClaim, str(claim, "metadata", "uid")); err != nil {
			return classify(CodeWorkloadUnreachable, err)
		}
	}
	return x.save(ctx, func(_ *Run, in *Installation, _ *Secrets) { in.Status.Registry.SizeGiB = size })
}

// registryCertificate writes what the registry's certificate comes from, and takes away what the other way left.
func (x *acq) registryCertificate(ctx context.Context, seed, wl *kamajik8s.Client) error {
	if why := x.in.RegistryTLSProblems(x.sec, time.Now()); len(why) > 0 {
		return permanent(CodeComponentUnhealthy, "%s.", why[0])
	}
	if x.in.Spec.Registry.tlsMode() == StoreTLSACMEDnsCF {
		return x.registrySecret(ctx, wl, registryACMESecret, "Opaque", map[string]any{storeACMETokenKey: x.sec.registryToken()})
	}
	own, err := x.registryOwn() // before anything goes: one that does not open must not end the renewal
	if err != nil {
		return err
	}
	// Two objects that renew the certificate: the Certificate first, or cert-manager would ask for another one.
	var left [][2]string
	for _, o := range [][2]string{{"certificates", "registry"}, {"issuers", "registry-acme"}} {
		obj, err := wl.GetCR(ctx, "cert-manager.io", "v1", o[0], FeatureRegistry, o[1])
		if err != nil {
			return classify(CodeWorkloadUnreachable, err)
		}
		if obj != nil {
			left = append(left, o)
		}
	}
	if len(left) > 0 {
		app, err := seed.GetApplication(ctx, argoNamespace, registryApp)
		if err != nil {
			return classify(CodeSeedAPIUnreachable, err)
		}
		if str(app, "spec", "source", "helm", "valuesObject", "tls", "mode") != StoreTLSUpload {
			return nil // ArgoCD would make them again: the registry's wave changes the Application, and the next look comes back here
		}
		if err := x.check(ctx); err != nil {
			return err
		}
		for _, o := range left {
			if err := wl.DeleteCR(ctx, "cert-manager.io", "v1", o[0], FeatureRegistry, o[1]); err != nil {
				return classify(CodeWorkloadUnreachable, err)
			}
		}
	}
	if err := wl.DeleteSecret(ctx, FeatureRegistry, registryACMESecret); err != nil {
		return classify(CodeWorkloadUnreachable, err)
	}
	return x.registrySecret(ctx, wl, registryTLSSecret, "kubernetes.io/tls", own)
}

// registryOwn is the operator's certificate as the Secret the registry serves from holds it. The front takes a new one
// without a restart.
func (x *acq) registryOwn() (map[string]any, error) {
	cert, key, err := x.sec.CertificateOf(CertRegistry).Open(x.r.CertificateKeys, x.in.ID, CertRegistry)
	if err != nil {
		return nil, permanent(CodeComponentUnhealthy, "The stored registry certificate does not open with the portal's encryption key (was the key changed?). Upload it again, then Retry.")
	}
	x.hide(key)
	return map[string]any{"tls.crt": cert, "tls.key": key}, nil
}

func (x *acq) registrySecret(ctx context.Context, wl *kamajik8s.Client, name, kind string, data map[string]any) error {
	s := object("v1", "Secret", FeatureRegistry, name)
	s["metadata"].(map[string]any)["labels"] = labels(x.bom, RenderInput{ID: x.in.ID}, FeatureRegistry)
	s["type"], s["stringData"] = kind, data
	return classify(CodeWorkloadUnreachable, wl.ApplyCore(ctx, "secrets", s))
}

// registryApplied runs once every wave is in: the operator's certificate again, which cert-manager may have written over
// before its objects went, and the record of what runs now.
func (x *acq) registryApplied(ctx context.Context, wl *kamajik8s.Client) error {
	if !x.registryOn() {
		return nil
	}
	if x.in.Spec.Registry.tlsMode() == StoreTLSUpload {
		own, err := x.registryOwn()
		if err != nil {
			return err
		}
		if err := x.registrySecret(ctx, wl, registryTLSSecret, "kubernetes.io/tls", own); err != nil {
			return err
		}
	}
	want := x.in.registryWanted()
	if st := x.in.Status.Registry; st != nil {
		if want.QuotaGiB = st.QuotaGiB; *st == want { // the provider's, which stage register gives it
			return nil
		}
	}
	return x.record(ctx, func(_ *Run, in *Installation, _ *Secrets) { in.Status.Registry = &want })
}

// registryWait adds to a wave that waits for the registry why its certificate is not there, in cert-manager's own words:
// a token that does not reach the zone is seen nowhere else. Every other error is answered as it is.
func (x *acq) registryWait(ctx context.Context, wl *kamajik8s.Client, err error) error {
	var se *stageErr
	if !x.registryOn() || x.in.Spec.Registry.tlsMode() != StoreTLSACMEDnsCF || !errors.As(err, &se) || se.kind != kindWait || !strings.Contains(se.msg, registryApp+" (") {
		return err
	}
	why := ""
	if cert, cerr := wl.GetCR(ctx, "cert-manager.io", "v1", "certificates", FeatureRegistry, "registry"); cerr == nil && cert != nil && condition(cert, "Ready") != "True" {
		why = str(cond(cert, "Ready"), "message")
	}
	if list, cerr := wl.ListCRs(ctx, "acme.cert-manager.io", "v1", "challenges", FeatureRegistry, ""); cerr == nil {
		for _, c := range list {
			if reason := str(c, "status", "reason"); reason != "" {
				why = reason
			}
		}
	}
	if why == "" {
		return err
	}
	return waiting(se.code, "%s The certificate for %s is not there yet: %s", se.msg, x.in.Spec.Registry.Host, clip(why))
}

// registerRegistry is the registry's part of stage register, after everything else of the stage is recorded: a registry
// that does not answer holds back no other provider, and one that was registered before not the rest of the apply: an
// upgrade must be able to end, and the Check says what is wrong with it.
func (x *acq) registerRegistry(ctx context.Context) error {
	if !x.registryOn() || x.in.Status.Registry == nil {
		return nil
	}
	r := x.in.Spec.Registry
	if _, err := probeRegistry(ctx, r.Host, r.Address); err != nil {
		why := fmt.Sprintf("The registry %s does not answer the portal at %s yet: %s", r.Host, r.Address, clip(err.Error()))
		if errors.Is(err, errRegistryPortal) {
			why = fmt.Sprintf("Nobody could log in to the registry yet: %s. It asks the portal at %s (spec.registry.portalURL), from the platform cluster's system machines.", clip(err.Error()), r.portalURL())
		}
		if !x.in.Status.Registry.registered() {
			return waiting(CodeComponentUnhealthy, "%s", why)
		}
		if err := x.note(ctx, StageItem{ID: "registry-ready", State: "warn", Message: why}); err != nil {
			return err
		}
	}
	register := func() (string, error) {
		if err := x.check(ctx); err != nil {
			return "", err
		}
		id, err := x.r.Register(ctx, RegistryProviderBody(x.renderInput(), x.sec.Registry, x.in.Status.Registry.Sandboxes && x.in.Spec.functions() != nil))
		if errors.Is(err, ErrProviderConflict) {
			return "", permanent(CodeProviderConflict, "%s", clip(err.Error()))
		}
		return id, err
	}
	id, err := register()
	if err != nil {
		return err
	}
	if registryProviderID(x.in) != id || x.in.Status.Registry.QuotaGiB != r.quotaGiB() {
		// Before the sandbox machines are touched: from here on the name and the address are fixed.
		if err := x.record(ctx, func(_ *Run, in *Installation, _ *Secrets) {
			in.Status.Providers.Registry, in.Status.Registry.QuotaGiB = id, r.quotaGiB()
		}); err != nil {
			return err
		}
	}
	if err := x.note(ctx, StageItem{ID: "registry-provider", State: "done", Message: "The registry provider is registered; spec.tenants.attach applies to it like to the other providers."}); err != nil {
		return err
	}
	choice := x.in.Spec.Tenants.AttachChoice()
	if x.r.Attach != nil && choice != (Tenants{Attach: x.in.Status.RegistryAttach}).AttachChoice() {
		done, note, err := x.r.Attach(ctx, x.in.ID, id, choice, x.actor())
		it := StageItem{ID: "attach:" + id, State: "done", Message: note}
		if err != nil {
			done, it.Message = false, "The attach choice was not applied: "+clip(err.Error())+" The next apply tries again."
		}
		if !done {
			it.State = "warn"
		} else if err := x.record(ctx, func(_ *Run, in *Installation, _ *Secrets) { in.Status.RegistryAttach = choice }); err != nil {
			return err
		}
		if err := x.note(ctx, it); err != nil {
			return err
		}
	}
	opened, err := x.registrySandboxes(ctx)
	if err != nil || !opened {
		return err
	}
	_, err = register() // the row now says that functions may run its images
	return err
}

// registrySandboxes opens the firewall of every sandbox machine for the registry, once, and only where functions are on:
// on any other site no sandbox machine is touched. The setting on the provider first, then the fence pass by the run
// itself. Meanwhile the release gate takes a machine with the rules it had (pve.CheckSandboxFence), so functions and
// sandboxes start all the while.
func (x *acq) registrySandboxes(ctx context.Context) (opened bool, err error) {
	if x.in.Status.Registry.Sandboxes || x.in.Spec.functions() == nil || x.r.FenceSandbox == nil {
		return false, nil
	}
	if s := x.run.Stages[x.si]; s.StartedAt != nil && s.Deadline != nil {
		if d := s.StartedAt.Add(registryFence); s.Deadline.Before(d) {
			if err := x.saveStage(ctx, func(s *Stage) { s.Deadline = &d }); err != nil {
				return false, err
			}
		}
	}
	if err := x.sandboxSite(ctx, ""); err != nil {
		return false, err
	}
	if err := x.r.FenceSandbox(ctx, x.in.ServiceID); err != nil {
		return false, waiting(CodeSandboxAccessFailed, "The firewall of the sandbox machines does not open the registry everywhere yet, so functions cannot run its images: %s. Functions and sandboxes start as before.", clip(err.Error()))
	}
	return true, x.record(ctx, func(_ *Run, in *Installation, _ *Secrets) { in.Status.Registry.Sandboxes = true })
}

// registryOpening is the address the firewall of the sandbox machines opens for the registry, "" for none.
func (in *Installation) registryOpening() string {
	st := in.Status.Registry
	if !st.registered() || !st.Sandboxes && in.Spec.functions() == nil {
		return ""
	}
	return st.Address
}
