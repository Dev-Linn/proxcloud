package org

import (
	"context"

	"github.com/mutex-solutions/proxcloud/internal/platform/rbac"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
)

// Policy is the org policy checker: resolves a user's role in an org and checks
// permissions via the RBAC kernel (static roles) or the roleDefinition
// collection (custom roles).
type Policy struct{ repo *Repo }

func NewPolicy(repo *Repo) *Policy { return &Policy{repo: repo} }

// role is the person's role in the organization, ok=false for somebody who is not a member. An error is the 503 of a read
// that failed (httpx.AccessUnchecked).
func (p *Policy) role(ctx context.Context, orgID, sub string) (role string, ok bool, err error) {
	m, err := p.repo.FindMember(ctx, orgID, sub)
	if err != nil {
		return "", false, httpx.AccessUnchecked(err)
	}
	if m == nil {
		return "", false, nil
	}
	return m.Role(), true, nil
}

// patterns is what a role of the organization grants. An error is the 503 of a read that failed.
func (p *Policy) patterns(ctx context.Context, orgID, role string) ([]string, error) {
	granted, err := p.repo.RolePatterns(ctx, orgID, role)
	return granted, httpx.AccessUnchecked(err)
}

// Facts collects what rbac.Decide needs to know about the person in the organization: the membership, its role and
// what the role grants (a built-in role from the table, a custom one from the roleDefinition collection). An error is
// the 503 to answer with, never a "no".
func (p *Policy) Facts(ctx context.Context, sub, orgID string) (rbac.Facts, error) {
	role, ok, err := p.role(ctx, orgID, sub)
	if err != nil || !ok {
		return rbac.Facts{}, err
	}
	granted, err := p.patterns(ctx, orgID, role)
	if err != nil {
		return rbac.Facts{}, err
	}
	return rbac.Facts{OrgMember: true, Role: role, Patterns: granted}, nil
}

// HasPermission reports whether the user's role in the org grants the perm key.
func (p *Policy) HasPermission(ctx context.Context, sub, orgID, permKey string) (bool, error) {
	f, err := p.Facts(ctx, sub, orgID)
	return rbac.Decide(f, permKey).Allowed, err
}

// UserRole returns the user's role and the RAW permission patterns it grants (what the org DTO's currentUserRole and
// currentUserPermissions expose): "" and none for somebody who is not a member.
func (p *Policy) UserRole(ctx context.Context, sub, orgID string) (role string, patterns []string, err error) {
	f, err := p.Facts(ctx, sub, orgID)
	return f.Role, f.Patterns, err
}

func (p *Policy) IsOwner(ctx context.Context, orgID, sub string) (bool, error) {
	role, ok, err := p.role(ctx, orgID, sub)
	return ok && role == rbac.RoleOwner, err
}

// Place names the organization for a refusal. A name that cannot be read is left out: the refusal stands without it.
func (p *Policy) Place(ctx context.Context, orgID string) *rbac.Place {
	at := &rbac.Place{ID: orgID}
	if o, err := p.repo.FindByID(ctx, orgID); err == nil && o != nil {
		at.Name = o.Name
	}
	return at
}

// refuse is the 403 with text and, in its details, what is missing and what the person holds (rbac.Refusal).
func (p *Policy) refuse(ctx context.Context, f rbac.Facts, orgID, permKey, text string) error {
	d := rbac.Decide(f, permKey)
	var at *rbac.Place
	if d.Visible {
		at = p.Place(ctx, orgID)
	}
	return httpx.Forbidden(text).WithDetails(d.Refusal(permKey, nil, at))
}

// RequirePermission returns a 403 *HTTPError if the user lacks the permission (refuse), and a 503 when that could not be
// read.
func (p *Policy) RequirePermission(ctx context.Context, sub, orgID, permKey string) error {
	f, err := p.Facts(ctx, sub, orgID)
	if err != nil || rbac.Decide(f, permKey).Allowed {
		return err
	}
	return p.refuse(ctx, f, orgID, permKey, "You do not have permission to perform this action: "+rbac.Description(permKey))
}

// RequireRoleWithinOwn is the rule for giving a role, and for changing or removing a member who
// holds it: nobody hands out, or takes away, more than they hold themselves.
//
//   - OWNER is the owners' own: only an OWNER grants it, changes it or removes its holder. An ADMIN
//     holds organization:manage_roles and organization:manage_members, which without this rule is
//     enough to become OWNER and remove the real one.
//   - MEMBER is the ordinary role every member manager may give and take (its permissions are the
//     baseline of belonging to the organization, not a delegation of the manager's own).
//   - Any other role, built-in or custom, must grant nothing the actor's own role does not.
func (p *Policy) RequireRoleWithinOwn(ctx context.Context, actorSub, orgID, role string) error {
	actor, err := p.actor(ctx, actorSub, orgID)
	if err != nil {
		return err
	}
	if role == rbac.RoleOwner {
		if actor.Role != rbac.RoleOwner {
			return httpx.Forbidden("Only an owner of the organization can grant, change or remove the OWNER role")
		}
		return nil
	}
	if role == rbac.RoleMember {
		return nil
	}
	wanted, err := p.patterns(ctx, orgID, role)
	if err != nil {
		return err
	}
	if missing := rbac.Missing(actor.Patterns, wanted); missing != "" {
		return p.refuse(ctx, actor, orgID, missing, "The role '"+role+"' holds permissions your own role does not, so you cannot grant, change or remove it")
	}
	return nil
}

// RequirePermissionsWithinOwn refuses a permission set that grants something the actor's own role
// does not: the rule for writing a custom role, which every holder of the role gets at once.
func (p *Policy) RequirePermissionsWithinOwn(ctx context.Context, actorSub, orgID string, permissions []string) error {
	actor, err := p.actor(ctx, actorSub, orgID)
	if err != nil {
		return err
	}
	if missing := rbac.Missing(actor.Patterns, permissions); missing != "" {
		return p.refuse(ctx, actor, orgID, missing, "A role cannot hold permissions your own role does not")
	}
	return nil
}

// actor is Facts of somebody who must be a member of the organization.
func (p *Policy) actor(ctx context.Context, sub, orgID string) (rbac.Facts, error) {
	f, err := p.Facts(ctx, sub, orgID)
	if err == nil && !f.OrgMember {
		err = httpx.Forbidden("You are not a member of this organization")
	}
	return f, err
}

// PromotionRedeemTarget resolves the organization and billing profile a promotion code is redeemed
// on (promotion.BillingProfileResolver). The caller must be a member of the organization that
// holds the profile, as before (a non-member gets the profile's 404), and must hold
// billing_profile:update there: redeeming mints credit on the profile and uses up the
// organization's one redemption of the code, which is a change to the profile and not a read of it.
func PromotionRedeemTarget(svc *Service, policy *Policy) func(ctx context.Context, billingProfileID, userSub string) (orgID, resolvedBPID string, err error) {
	return func(ctx context.Context, billingProfileID, userSub string) (string, string, error) {
		o, err := svc.GetOrganizationForBillingProfile(ctx, billingProfileID, userSub)
		if err != nil {
			return "", "", err
		}
		if err := policy.RequirePermission(ctx, userSub, o.ID, rbac.BillingProfileUpdate); err != nil {
			return "", "", err
		}
		return o.ID, billingProfileID, nil
	}
}
