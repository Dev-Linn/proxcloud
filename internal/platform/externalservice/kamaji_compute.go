package externalservice

// kamaji_compute.go tells the Proxmox provider of a Kubernetes provider (config.cluster.proxmoxServiceId) where nobody named
// one: for FillLocations, at a create and at a save of another address. It is about providers with a Proxmox API address of
// their own (config.cluster.pveApiUrl), which serve one Proxmox cluster: without the name, a cluster of a project with two
// got its tokens from the first one attached. A provider without that address takes the one of whichever Proxmox the project
// has, so it may serve several and is never named here.

import (
	"context"
	"slices"
	"strings"

	"github.com/mutex-solutions/proxcloud/internal/cloud/kamaji"
)

// KamajiComputeFor is the Proxmox provider that es, a Kubernetes provider that names none, belongs to; "" when that
// cannot be told, or when es may serve several.
func (s *Service) KamajiComputeFor(ctx context.Context, es *ExternalService) (string, error) {
	all, err := s.repo.FindAll(ctx)
	if err != nil {
		return "", err
	}
	return s.kamajiComputeFor(ctx, es, all, nil)
}

// pveAt are the Proxmox providers among all that answer at address. Of those that are DISABLED none is in at while another
// one is enabled, and hidden says that there was one.
func pveAt(address string, all []ExternalService) (at []string, hidden bool) {
	enabled := slices.ContainsFunc(all, func(es ExternalService) bool { return es.IsProxmox() && es.IsNotDisabled() })
	for i := range all {
		switch es := &all[i]; {
		case !es.PVEAnswersAt(address):
		case enabled && es.IsDisabled():
			hidden = true
		default:
			at = append(at, es.ID)
		}
	}
	return at, hidden
}

// kamajiComputeFor goes by the managed-services installation that registered es, then by the address es holds: the one
// Proxmox provider that answers there. An address that no provider lists (a name or a forwarded port that only the
// management cluster uses) leaves the only provider there is. One that only a disabled provider lists, beside an enabled one,
// leaves the question open. Not by the region: the installer and the provider form write the same key by default, so an equal
// one proves nothing. joining is a Proxmox provider about to be stored, nil for none.
func (s *Service) kamajiComputeFor(ctx context.Context, es *ExternalService, all []ExternalService, joining *ExternalService) (string, error) {
	address := es.KamajiConfig().Defaults.PVEAPIURL
	if address == "" {
		return "", nil
	}
	var proxmox []string
	for i := range all {
		if all[i].IsProxmox() {
			proxmox = append(proxmox, all[i].ID)
		}
	}
	if id := str(es.Config[installationKey]); id != "" {
		on, err := s.repo.installationService(ctx, id)
		if err != nil {
			return "", err
		}
		if slices.Contains(proxmox, on) {
			return on, nil
		}
	}
	if joining != nil {
		all = append(slices.Clone(all), *joining)
	}
	switch at, hidden := pveAt(address, all); {
	case len(at) == 1:
		return at[0], nil
	case len(at) == 0 && !hidden && len(proxmox) == 1:
		return proxmox[0], nil
	}
	return "", nil
}

// KamajiComputeMoved is the Proxmox provider that es belongs to after its address was changed, "" when that cannot be
// told; was is the one it named with the old address. The new address comes first, also before the installation: a
// provider that lists it is the one, and was stays when it is among them.
func (s *Service) KamajiComputeMoved(ctx context.Context, es *ExternalService, was string) (string, error) {
	all, err := s.repo.FindAll(ctx)
	if err != nil {
		return "", err
	}
	at, _ := pveAt(es.KamajiConfig().Defaults.PVEAPIURL, all)
	switch {
	case slices.Contains(at, was):
		return was, nil
	case len(at) == 1:
		return at[0], nil
	}
	id, err := s.kamajiComputeFor(ctx, es, all, nil)
	if err != nil || len(at) > 0 && !slices.Contains(at, id) {
		return "", err
	}
	return id, nil
}

// KamajiAddressElsewhere is the Proxmox provider that lists the address of a Kubernetes provider when compute does not:
// tokens of compute would go to it. nil when nobody lists the address, when compute does, and when the managed-services
// installation that registered the Kubernetes provider runs on compute: its own machines are made through that address.
func (s *Service) KamajiAddressElsewhere(ctx context.Context, d kamaji.ClusterDefaults, compute *ExternalService) (*ExternalService, error) {
	if d.PVEAPIURL == "" || compute.PVEAnswersAt(d.PVEAPIURL) {
		return nil, nil
	}
	all, err := s.repo.FindAll(ctx)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(all, func(es ExternalService) bool { return es.PVEAnswersAt(d.PVEAPIURL) })
	if i < 0 {
		return nil, nil
	}
	if d.PlatformInstallationID != "" {
		if on, err := s.repo.installationService(ctx, d.PlatformInstallationID); err != nil || on == compute.ID {
			return nil, err
		}
	}
	return &all[i], nil
}

// MayHoldWorkers reports whether new clusters of a Kubernetes provider with these settings may have their workers on this
// Proxmox provider: the settings name it or none, or it answers at their address.
func (e *ExternalService) MayHoldWorkers(d kamaji.ClusterDefaults) bool {
	return e.IsProxmox() && (d.ProxmoxServiceID == "" || d.ProxmoxServiceID == e.ID || e.PVEAnswersAt(d.PVEAPIURL))
}

// PVEAnswersAt reports whether url is one of the API addresses this Proxmox provider lists (apiUrl, apiUrls).
func (e *ExternalService) PVEAnswersAt(url string) bool {
	c := e.PVEConfig()
	return e.IsProxmox() && !SamePVEAddress(url, "") &&
		slices.ContainsFunc(append([]string{c.APIURL}, c.APIURLs...), func(u string) bool { return SamePVEAddress(u, url) })
}

// SamePVEAddress compares two Proxmox API addresses as pve.New reads them.
func SamePVEAddress(a, b string) bool {
	plain := func(u string) string {
		return strings.TrimSuffix(strings.TrimRight(strings.ToLower(strings.TrimSpace(u)), "/"), "/api2/json")
	}
	return plain(a) == plain(b)
}
