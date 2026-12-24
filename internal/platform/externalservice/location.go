package externalservice

// location.go: which Proxmox provider each provider row belongs to, and the fields an upgrade writes once so that nobody
// has to guess it later: the region of a Proxmox provider that names none, and the link of the others. A location is a
// Proxmox provider; its id is the location's id.

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/audit"
)

// ProxmoxServiceIDKey is the config key that names the location of a database provider, an object store or a file
// server. Kubernetes and sandbox providers have a field of their own for it (locationField).
const ProxmoxServiceIDKey = "proxmoxServiceId"

// installationKey marks a row that a managed-services run registered (platformlife.ProviderMarker, which imports this
// package).
const installationKey = "platformInstallationId"

// locationField is the block of config that holds the link to the location ("" = config itself). ok is false for a kind
// that has none: Proxmox is its own location, and a DNS server belongs to every one.
func (e *ExternalService) locationField() (block string, ok bool) {
	switch {
	case e.IsKamaji():
		return "cluster", true
	case e.IsSandbox():
		return "sandbox", true
	case e.IsDbaas(), e.IsObjectStore(), e.IsTrueNAS():
		return "", true
	}
	return "", false
}

func (e *ExternalService) namedLocation() string {
	block, ok := e.locationField()
	if !ok {
		return ""
	}
	at := e.Config
	if block != "" {
		at, _ = e.Config[block].(map[string]any)
	}
	return str(at[ProxmoxServiceIDKey])
}

// LocationOf is the Proxmox provider es belongs to: itself, the one its managed-services installation is on, or the one
// it names. "" = it belongs to every location (DNS, a Kubernetes provider without a Proxmox address of its own), or nobody
// has said which.
func (s *Service) LocationOf(ctx context.Context, es *ExternalService) (string, error) {
	if es.IsProxmox() {
		return es.ID, nil
	}
	if in := str(es.Config[installationKey]); in != "" {
		if id, err := s.repo.installationService(ctx, in); err != nil || id != "" {
			return id, err
		}
	}
	return es.namedLocation(), nil
}

// installationService is the Proxmox provider of a managed-services installation, "" when the installation is gone.
func (r *Repo) installationService(ctx context.Context, id string) (string, error) {
	var in struct {
		ServiceID string `json:"serviceId"`
	}
	if err := r.installations.Ensure(ctx); err != nil { // the caller may be in a transaction, which a missing table would end
		return "", err
	}
	_, err := r.installations.Get(ctx, id, &in)
	return in.ServiceID, err
}

// Filled is one field of a provider row that ProxCloud wrote by itself: FillLocations, FillRegions, or a save that gave a
// Kubernetes provider another Proxmox address (Was is then what it named before).
type Filled struct{ ServiceID, Name, Field, Value, Was string }

// AuditLog writes an audit event in the transaction of ctx (audit.Service.Log); nil = none is written.
type AuditLog func(ctx context.Context, ev audit.AuditEvent) error

// AuditEvent is the record of it.
func (f Filled) AuditEvent() audit.AuditEvent {
	ev := audit.SystemEvent()
	ev.Action, ev.Outcome = audit.ActionUpdate, audit.OutcomeSuccess
	ev.ResourceType, ev.ResourceID, ev.ResourceDisplayName = "EXTERNAL_SERVICE", f.ServiceID, f.Name
	change := audit.PropertyChange{Field: f.Field, NewValue: f.Value}
	if f.Was != "" {
		change.OldValue = f.Was
	}
	ev.Changes = []audit.PropertyChange{change}
	return ev
}

// FillLocations writes the location into the rows that name none, where the answer is certain, and never replaces a
// value. It runs at the start of the API and before a further Proxmox provider is stored: while there is one, everything
// belongs to it. joining is that provider, nil for none. open are the rows it could not tell on a site with several.
//
//   - A Kubernetes provider goes by its installation and by the Proxmox address it holds, never by the region
//     (kamajiComputeFor). One without an address may serve several Proxmox providers: it is never named, nor open.
//   - A database or sandbox provider: the only one there is, else the one with its region key. The installer writes both
//     keys from one setting.
//   - An object store or a file server: only by the region key, with one Proxmox provider too. The keys of regions count
//     and never region, which is the signing region of a store and often us-east-1.
//
// The other rows an installation made need nothing: LocationOf reads the installation.
//
// Each field and its audit event are stored together: an error leaves every row as it was, and filled is then empty.
func (s *Service) FillLocations(ctx context.Context, fallback string, joining *ExternalService, log AuditLog) (filled []Filled, open []string, err error) {
	if err := s.repo.ensure(ctx); err != nil {
		return nil, nil, err
	}
	err = s.repo.db.WithTx(ctx, func(ctx context.Context) error {
		if err := s.repo.db.LockXact(ctx, PVEProvidersLock); err != nil {
			return err
		}
		rows, err := s.repo.FindAll(ctx)
		if err != nil {
			return err
		}
		pves := slices.DeleteFunc(slices.Clone(rows), func(e ExternalService) bool { return !e.IsProxmox() })
		if len(pves) == 0 {
			return nil
		}
		for i := range rows {
			es := &rows[i]
			block, ok := es.locationField()
			if !ok || es.namedLocation() != "" || str(es.Config[installationKey]) != "" && !es.IsKamaji() {
				continue
			}
			if _, has := es.Config[block].(map[string]any); block != "" && !has {
				continue // not set up yet
			}
			at := ""
			switch {
			case es.IsKamaji():
				if es.KamajiConfig().Defaults.PVEAPIURL == "" {
					continue
				}
				if at, err = s.kamajiComputeFor(ctx, es, rows, joining); err != nil {
					return err
				}
			case len(pves) == 1 && !es.IsObjectStore() && !es.IsTrueNAS():
				at = pves[0].ID
			default:
				at = locationByRegion(es, pves, fallback)
			}
			if at == "" {
				if len(pves) > 1 {
					open = append(open, es.Name)
				}
				continue
			}
			field := strings.Join(slices.DeleteFunc([]string{"config", block, ProxmoxServiceIDKey}, func(p string) bool { return p == "" }), ".")
			wrote, err := s.repo.setEmpty(ctx, Filled{ServiceID: es.ID, Name: es.Name, Field: field, Value: at}, func(now *ExternalService) bool { return now.namedLocation() == "" }, log)
			if err != nil {
				return err
			}
			filled = append(filled, wrote...)
		}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	return filled, open, nil
}

// locationByRegion is the one Proxmox provider whose region is a region of es, "" when there is none or more than one.
func locationByRegion(es *ExternalService, pves []ExternalService, fallback string) (at string) {
	for i := range pves {
		if slices.Contains(es.RegionNames(), pves[i].PVERegionInEffect(fallback)) {
			if at != "" {
				return ""
			}
			at = pves[i].ID
		}
	}
	return at
}

// NamedBy are the names of the providers that name the Proxmox provider id as their location.
func (s *Service) NamedBy(ctx context.Context, id string) (names []string, err error) {
	rows, err := s.repo.FindAll(ctx)
	for i := range rows {
		if rows[i].namedLocation() == id {
			names = append(names, rows[i].Name)
		}
	}
	return names, err
}

// ensure makes the tables the fills use: in a transaction a missing one is an error, not an empty one.
func (r *Repo) ensure(ctx context.Context) error {
	for _, c := range []*pgdoc.Store{r.col, r.installations, r.db.C("project"), r.db.C("cloudResource"), r.db.C("auditEvent")} {
		if err := c.Ensure(ctx); err != nil {
			return err
		}
	}
	return nil
}

// setEmpty writes one field of a row, with its audit event, while empty still says so of the row as it is stored, locked
// until the end of the transaction: an operator's save in between stands. It answers what it wrote.
func (r *Repo) setEmpty(ctx context.Context, f Filled, empty func(*ExternalService) bool, log AuditLog) ([]Filled, error) {
	var now ExternalService
	if found, err := r.col.GetForUpdate(ctx, f.ServiceID, &now); err != nil || !found || !empty(&now) {
		return nil, err
	}
	if ok, err := r.col.SetByID(ctx, f.ServiceID, pgdoc.M{f.Field: f.Value}, nil); err != nil || !ok {
		return nil, err
	}
	if log != nil {
		if err := log(ctx, f.AuditEvent()); err != nil {
			return nil, fmt.Errorf("audit %s of %s: %w", f.Field, f.ServiceID, err)
		}
	}
	return []Filled{f}, nil
}

// FillRegions writes the region in effect into each Proxmox provider that names none, so that another
// PROXCLOUD_DEFAULT_REGION, or a service switched on or off, cannot move it. A provider whose projects or resources
// carry another region is left as it is, and named in open with the region found. The audit is as with FillLocations.
func (s *Service) FillRegions(ctx context.Context, fallback string, log AuditLog) (filled []Filled, open []string, err error) {
	if err := s.repo.ensure(ctx); err != nil {
		return nil, nil, err
	}
	err = s.repo.db.WithTx(ctx, func(ctx context.Context) error {
		if err := s.repo.db.LockXact(ctx, PVEProvidersLock); err != nil {
			return err
		}
		rows, err := s.repo.FindAll(ctx)
		if err != nil {
			return err
		}
		unset := func(e *ExternalService) bool { return strings.TrimSpace(str(e.Config["region"])) == "" }
		for i := range rows {
			es := &rows[i]
			if !es.IsProxmox() || !unset(es) {
				continue
			}
			region := es.PVERegionInEffect(fallback)
			used, err := s.repo.regionsInUse(ctx, es.ID)
			if err != nil {
				return err
			}
			if j := slices.IndexFunc(used, func(r string) bool { return r != region }); j >= 0 {
				open = append(open, fmt.Sprintf("%s: it would be %s, but its projects or resources carry %s", es.Name, region, used[j]))
				continue
			}
			wrote, err := s.repo.setEmpty(ctx, Filled{ServiceID: es.ID, Name: es.Name, Field: "config.region", Value: region}, unset, log)
			if err != nil {
				return err
			}
			filled = append(filled, wrote...)
		}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	return filled, open, nil
}

// RegionsInUse are the regions the projects bound to a provider and its resources carry.
func (s *Service) RegionsInUse(ctx context.Context, id string) ([]string, error) {
	return s.repo.regionsInUse(ctx, id)
}

// regionsInUse are the regions the projects bound to the provider and its resources carry; one that names none is no use.
func (r *Repo) regionsInUse(ctx context.Context, id string) ([]string, error) {
	out, err := r.db.C("cloudResource").Distinct(ctx, "region", pgdoc.M{"serviceId": id})
	if err != nil {
		return nil, err
	}
	var projects []struct {
		Services []struct {
			ServiceID string `json:"serviceId"`
			Region    string `json:"region"`
		} `json:"services"`
	}
	if err := r.db.C("project").Find(ctx, pgdoc.M{"services": pgdoc.M{"$contains": pgdoc.M{"serviceId": id}}}, &projects); err != nil {
		return nil, err
	}
	for _, p := range projects {
		for _, b := range p.Services {
			if b.ServiceID == id {
				out = append(out, b.Region)
			}
		}
	}
	return slices.DeleteFunc(out, func(r string) bool { return strings.TrimSpace(r) == "" }), nil
}
