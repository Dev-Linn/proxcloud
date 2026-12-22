package org

import (
	"context"
	"sync"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
)

// Repo backs the organization + organization_members tables + a project
// count (the project domain lands in a later slice; we only count here).
type Repo struct {
	orgs     *pgdoc.Store
	members  *pgdoc.Store
	projects *pgdoc.Store
	roles    *pgdoc.Store
	invites  *pgdoc.Store
	// The sso package's stores (it imports this one), for DeleteOrganization.
	ssoProviders *pgdoc.Store
	ssoDomains   *pgdoc.Store
	ssoRetired   *pgdoc.Store

	tablesMu sync.Mutex
	tablesOK bool
}

func NewRepo(db *pgdoc.DB) *Repo {
	return &Repo{
		orgs:     db.C("organization"),
		members:  db.C("organization_members"),
		projects: db.C("project"),
		roles:    db.C("roleDefinition"),
		invites:  db.C("organizationInvite"),

		ssoProviders: db.C("org_identity_provider"),
		ssoDomains:   db.C("org_sso_domain"),
		ssoRetired:   db.C("org_sso_retired_alias"),
	}
}

// tables are the tables a transaction of this package may touch: they must exist before it starts (ensureTables).
func (r *Repo) tables() []*pgdoc.Store {
	return []*pgdoc.Store{r.orgs, r.members, r.projects, r.roles, r.invites, r.ssoProviders, r.ssoDomains, r.ssoRetired}
}

func (r *Repo) EnsureIndexes(ctx context.Context) error {
	for _, s := range r.tables() {
		if err := s.Ensure(ctx); err != nil {
			return err
		}
	}
	if err := r.members.EnsureIndex(ctx, "org_sub_unique", true,
		pgdoc.F("organizationId"), pgdoc.F("sub")); err != nil {
		return err
	}
	if err := r.members.EnsureIndex(ctx, "sub", false, pgdoc.F("sub")); err != nil {
		return err
	}
	// roleDefinition: unique compound index on (organizationId, name).
	return r.roles.EnsureIndex(ctx, "org_name_unique", true,
		pgdoc.F("organizationId"), pgdoc.F("name"))
}

// --- organizations ---

func (r *Repo) Insert(ctx context.Context, o *Organization) (*Organization, error) {
	now := time.Now().UTC()
	o.CreatedAt, o.UpdatedAt = &now, &now
	id, err := r.orgs.InsertOne(ctx, o)
	if err != nil {
		return nil, err
	}
	o.ID = id
	return o, nil
}

func (r *Repo) Save(ctx context.Context, o *Organization) error {
	now := time.Now().UTC()
	o.UpdatedAt = &now
	_, err := r.orgs.SetByID(ctx, o.ID, pgdoc.M{
		"name": o.Name, "description": o.Description, "billingProfileId": o.BillingProfileID,
		"customInfo": o.CustomInfo, "updatedAt": now,
	}, nil)
	return err
}

func (r *Repo) FindByID(ctx context.Context, id string) (*Organization, error) {
	var o Organization
	found, err := r.orgs.Get(ctx, id, &o)
	if err != nil || !found {
		return nil, err // unknown/malformed id => not found
	}
	return &o, nil
}

// FindAllByBillingProfileID returns every org referencing a billing profile.
// Normally 0 or 1; the caller filters by membership and takes the first
// (see getOrganizationForBillingProfile).
func (r *Repo) FindAllByBillingProfileID(ctx context.Context, bpID string) ([]Organization, error) {
	var out []Organization
	if err := r.orgs.Find(ctx, pgdoc.M{"billingProfileId": bpID}, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func (r *Repo) FindByIDs(ctx context.Context, ids []string) ([]Organization, error) {
	if len(ids) == 0 {
		return []Organization{}, nil
	}
	var out []Organization
	if err := r.orgs.Find(ctx, pgdoc.M{"_id": pgdoc.M{"$in": ids}}, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func (r *Repo) CountProjects(ctx context.Context, orgID string) (int64, error) {
	return r.projects.Count(ctx, pgdoc.M{"organizationId": orgID})
}

// ErrHasProjects and ErrHasSSO are the refusals of DeleteOrganization, in the words of the two consoles; the Admin API
// answers its own (adminapi orgDelete).
var (
	ErrHasProjects = httpx.BadRequest("Cannot delete organization with associated projects. Please delete or move all projects first.")
	ErrHasSSO      = httpx.BadRequest("Remove the organization's SSO configuration and domains first.")
)

// DeleteOrganization deletes the organization with its invitations, custom roles and memberships, in one transaction
// under the member lock every writer of those rows takes (InOrganization): 404 when it is gone, ErrHasProjects (with
// how many) while any project, in any status, is in it, ErrHasSSO while a configured identity provider or a domain claim,
// pending or verified, is its own. A refusal changes nothing. The billing profile and its history, and promotion
// redemptions, stay. It writes no audit event: each caller has its own.
//
// A provider that is only a draft (sso.Provider without a protocol) is no refusal: opening the SSO page makes one, the
// identity service never heard of it and no page removes it. It goes too, its alias retired as sso.Service.Delete does,
// so a configuration in flight that reached the identity service first signs nobody in.
func (r *Repo) DeleteOrganization(ctx context.Context, id string) (projects int64, err error) {
	err = r.InOrganization(ctx, id, func(ctx context.Context) error {
		of := pgdoc.M{"organizationId": id}
		if projects, err = r.CountProjects(ctx, id); err != nil {
			return err
		}
		if projects > 0 {
			return ErrHasProjects
		}
		configured, err := r.ssoProviders.Exists(ctx, pgdoc.M{"organizationId": id, "protocol": pgdoc.M{"$gt": ""}})
		if err != nil {
			return err
		}
		claimed, err := r.ssoDomains.Exists(ctx, of)
		if err != nil {
			return err
		}
		if configured || claimed {
			return ErrHasSSO
		}
		drafts, err := r.ssoProviders.Distinct(ctx, "alias", of)
		if err != nil {
			return err
		}
		for _, alias := range drafts {
			if err := r.ssoRetired.Upsert(ctx, alias, pgdoc.M{}); err != nil {
				return err
			}
		}
		for _, s := range []*pgdoc.Store{r.ssoProviders, r.invites, r.roles, r.members} {
			if _, err := s.DeleteMany(ctx, of); err != nil {
				return err
			}
		}
		_, err = r.orgs.DeleteByID(ctx, id)
		return err
	})
	return projects, err
}

// ProjectPaidBy names one live project this billing profile pays for, "" when there is none: its own profile, or with none of its
// own its organization's. The rule is project.Repo.AllByBillingProfile's, which this package cannot import.
func (r *Repo) ProjectPaidBy(ctx context.Context, bpID string) (string, error) {
	orgs, err := r.FindAllByBillingProfileID(ctx, bpID)
	if err != nil {
		return "", err
	}
	ids := make([]string, 0, len(orgs))
	for i := range orgs {
		ids = append(ids, orgs[i].ID)
	}
	var p struct {
		Name string `json:"name"`
	}
	found, err := r.projects.FindOne(ctx, pgdoc.M{"status": pgdoc.M{"$ne": "DELETED"}, "$or": []pgdoc.M{
		{"billingProfileId": bpID},
		{"organizationId": pgdoc.M{"$in": ids}, "$or": []pgdoc.M{{"billingProfileId": nil}, {"billingProfileId": ""}}},
	}}, &p)
	if err != nil || !found {
		return "", err
	}
	return p.Name, nil
}

// --- members ---

func (r *Repo) FindMember(ctx context.Context, orgID, sub string) (*Member, error) {
	var m Member
	found, err := r.members.FindOne(ctx, pgdoc.M{"organizationId": orgID, "sub": sub}, &m)
	if err != nil || !found {
		return nil, err
	}
	return &m, nil
}

func (r *Repo) Members(ctx context.Context, orgID string) ([]Member, error) {
	var out []Member
	if err := r.members.Find(ctx, pgdoc.M{"organizationId": orgID}, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func (r *Repo) OrgIDsForSub(ctx context.Context, sub string) ([]string, error) {
	ms, err := r.MembersForSub(ctx, sub)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(ms))
	for _, m := range ms {
		ids = append(ids, m.OrganizationID)
	}
	return ids, nil
}

// MembersForSub returns every membership of sub (across orgs), so callers can
// filter by role (e.g. the project list's OWNER/ADMIN org-visibility rule).
func (r *Repo) MembersForSub(ctx context.Context, sub string) ([]Member, error) {
	var ms []Member
	if err := r.members.Find(ctx, pgdoc.M{"sub": sub}, &ms); err != nil {
		return nil, err
	}
	return ms, nil
}

// --- custom roles (roleDefinition) ---

func (r *Repo) InsertRole(ctx context.Context, role *Role) (*Role, error) {
	now := time.Now().UTC()
	role.CreatedAt, role.UpdatedAt = &now, &now
	var id string
	err := r.InOrganization(ctx, role.OrganizationID, func(ctx context.Context) (err error) {
		id, err = r.roles.InsertOne(ctx, role)
		return err
	})
	if err != nil {
		return nil, err
	}
	role.ID = id
	return role, nil
}

// SaveRole persists the mutable role fields (description + permissions).
func (r *Repo) SaveRole(ctx context.Context, role *Role) error {
	now := time.Now().UTC()
	role.UpdatedAt = &now
	_, err := r.roles.SetByID(ctx, role.ID, pgdoc.M{
		"description": role.Description, "permissions": role.Permissions, "updatedAt": now,
	}, nil)
	return err
}

func (r *Repo) FindRoleByID(ctx context.Context, id string) (*Role, error) {
	var role Role
	found, err := r.roles.Get(ctx, id, &role)
	if err != nil || !found {
		return nil, err
	}
	return &role, nil
}

func (r *Repo) FindRoleByOrgAndName(ctx context.Context, orgID, name string) (*Role, error) {
	var role Role
	found, err := r.roles.FindOne(ctx, pgdoc.M{"organizationId": orgID, "name": name}, &role)
	if err != nil || !found {
		return nil, err
	}
	return &role, nil
}

func (r *Repo) ExistsRoleByOrgAndName(ctx context.Context, orgID, name string) (bool, error) {
	return r.roles.Exists(ctx, pgdoc.M{"organizationId": orgID, "name": name})
}

func (r *Repo) RolesByOrg(ctx context.Context, orgID string) ([]Role, error) {
	var out []Role
	if err := r.roles.Find(ctx, pgdoc.M{"organizationId": orgID}, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func (r *Repo) DeleteRole(ctx context.Context, id string) error {
	_, err := r.roles.DeleteByID(ctx, id)
	return err
}

// RolePermissions returns the raw permission patterns of a custom role by name,
// or [] if not found.
func (r *Repo) RolePermissions(ctx context.Context, orgID, name string) ([]string, error) {
	role, err := r.FindRoleByOrgAndName(ctx, orgID, name)
	if err != nil || role == nil {
		return []string{}, err
	}
	return role.Permissions, nil
}
