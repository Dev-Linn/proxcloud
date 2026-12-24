package project

import (
	"context"

	"github.com/mutex-solutions/proxcloud/internal/platform/org"
	"github.com/mutex-solutions/proxcloud/internal/platform/rbac"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
)

// Policy is the project-side permission checker. Org-level permission resolution is
// delegated to the org Policy; project-level checks add the rule that a
// project OWNER is treated as an ADMIN for permission purposes (even if their
// org role is MEMBER), as long as they still belong to the project's organization.
type Policy struct{ org *org.Policy }

func NewPolicy(orgPolicy *org.Policy) *Policy { return &Policy{org: orgPolicy} }

// RequireOrgPermission gates an org-level permission (e.g. project:create is
// granted at the org level).
func (p *Policy) RequireOrgPermission(ctx context.Context, sub, orgID, permKey string) error {
	return p.org.RequirePermission(ctx, sub, orgID, permKey)
}

// RequireProjectPermission: a project OWNER always has ADMIN-level permissions;
// otherwise fall back to the user's org-level permission. Denies with the
// project-scoped 403 message and what is missing in its details (rbac.Refusal);
// a 503 when that could not be read.
func (p *Policy) RequireProjectPermission(ctx context.Context, sub string, proj *Project, permKey string) error {
	d, err := p.decide(ctx, sub, proj, permKey)
	if err != nil || d.Allowed {
		return err
	}
	var at, in *rbac.Place
	if d.Visible {
		at = &rbac.Place{ID: proj.ID, Name: proj.Name}
		if proj.OrganizationID != "" {
			in = p.org.Place(ctx, proj.OrganizationID)
		}
	}
	return httpx.Forbidden("You do not have permission to perform this action on this project: " + rbac.Description(permKey)).
		WithDetails(d.Refusal(permKey, at, in))
}

// HasProjectPermission is RequireProjectPermission as a yes or no. An error is a read that failed: not a no.
func (p *Policy) HasProjectPermission(ctx context.Context, sub string, proj *Project, permKey string) (bool, error) {
	d, err := p.decide(ctx, sub, proj, permKey)
	return d.Allowed, err
}

// decide collects the facts about sub in the project and its organization and asks rbac.Decide.
func (p *Policy) decide(ctx context.Context, sub string, proj *Project, permKey string) (rbac.Decision, error) {
	var f rbac.Facts
	if proj != nil && sub != "" {
		if proj.OrganizationID != "" {
			var err error
			if f, err = p.org.Facts(ctx, sub, proj.OrganizationID); err != nil {
				return rbac.Decision{}, err
			}
		}
		f.Project = projectFacts(proj, sub)
	}
	return rbac.Decide(f, permKey), nil
}

func projectFacts(p *Project, sub string) *rbac.ProjectFacts {
	return &rbac.ProjectFacts{NoOrganization: p.OrganizationID == "", Member: p.IsMember(sub), Owner: p.IsUserOwner(sub)}
}
