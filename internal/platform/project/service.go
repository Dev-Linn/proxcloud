package project

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/platform/billing"
	"github.com/mutex-solutions/proxcloud/internal/platform/org"
	"github.com/mutex-solutions/proxcloud/internal/platform/platformconfig"
	"github.com/mutex-solutions/proxcloud/internal/platform/rbac"
	"github.com/mutex-solutions/proxcloud/internal/platform/user"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
)

// Service is the project business layer (platform subset; cloud bootstrap
// deferred).
type Service struct {
	repo        *Repo
	orgRepo     *org.Repo
	billing     *billing.Repo
	users       *user.Repo
	platformcfg *platformconfig.Repo // project-provisioning-quota (default config); nil-safe
	// noDeletionJob: nothing in this installation runs the deletion job (SetNoDeletionJob), so DeleteNow and
	// ScheduleDeletion refuse.
	noDeletionJob bool
}

// SetNoDeletionJob tells the service that the deletion job never runs here (cmd/api: the job scheduler is off and so
// are the debug triggers). DeleteNow then refuses instead of leaving the project DELETE_IN_PROGRESS for good, and a
// scheduled delete refuses instead of answering SCHEDULED_FOR_DELETION for a delete nothing will carry out.
func (s *Service) SetNoDeletionJob(off bool) { s.noDeletionJob = off }

var ErrNoDeletionJob = httpx.NewError(http.StatusConflict, http.StatusConflict, "This installation cannot delete a project yet: the job that "+
	"deletes a project and its cloud resources runs only with the job scheduler, and the scheduler is off. Nothing was changed. "+
	"The operator turns it on with PROXCLOUD_JOBS_SCHEDULER_ENABLED=true (--scheduler on a Compose install)")

func NewService(repo *Repo, orgRepo *org.Repo, b *billing.Repo, users *user.Repo, platformcfg *platformconfig.Repo) *Service {
	return &Service{repo: repo, orgRepo: orgRepo, billing: b, users: users, platformcfg: platformcfg}
}

// CreateProject builds memberships from the org's members, defaults to DISABLED,
// and flips to ENABLED only when billing is off or the org's billing profile is
// ACTIVE. (Cloud bootstrap on ENABLED is deferred.)
func (s *Service) CreateProject(ctx context.Context, creatorSub, name, orgID string, memberSubs []string) (*Project, error) {
	if name == "" {
		return nil, httpx.BadRequest("The project name must not be null ")
	}
	o, err := s.orgRepo.FindByID(ctx, orgID)
	if err != nil {
		return nil, err
	}
	if o == nil {
		return nil, httpx.NotFound("Organization not found")
	}
	members, err := s.orgRepo.Members(ctx, orgID)
	if err != nil {
		return nil, err
	}
	p := &Project{
		Name:           name,
		Owner:          creatorSub,
		CustomInfo:     map[string]any{},
		Status:         StatusDisabled,
		Memberships:    toMemberships(members, creatorSub, memberSubs),
		Services:       []any{},
		OrganizationID: orgID,
	}
	// ENABLE is gated on whether billing is configured: when a billingConfiguration exists, a
	// project only ENABLEs once its org's billing profile is ACTIVE; with billing unconfigured it
	// ENABLEs immediately.
	_, _, billingConfigured, err := s.billing.Configuration(ctx)
	if err != nil {
		return nil, err
	}
	if billingConfigured {
		// Enforce the project provisioning quota: the per-bp quota wins when both it AND the
		// platform default are enabled, else the platform default applies; count is the org's
		// projects (all share the org's bp).
		exceeded, err := s.isProjectsQuotaExceeded(ctx, o.BillingProfileID, orgID)
		if err != nil {
			return nil, err
		}
		if exceeded {
			return nil, httpx.BadRequest("Your projects limit has been reached")
		}
		active, err := s.billing.IsActive(ctx, o.BillingProfileID)
		if err != nil {
			return nil, err
		}
		if active {
			p.Status = StatusEnabled
		}
	} else {
		p.Status = StatusEnabled
	}
	err = s.orgRepo.InOrganization(ctx, orgID, func(ctx context.Context) error {
		_, err := s.repo.Insert(ctx, p)
		return err
	})
	if err != nil {
		return nil, err
	}
	return p, nil
	// NOTE: if status == ENABLED, cloud external services are bootstrapped here.
}

// isProjectsQuotaExceeded: the per-bp quota applies only when BOTH the platform default AND the bp
// quota are enabled (count ≥ bp.limit); otherwise the platform default applies (count ≥
// platform.limit); else no limit. The count is the org's projects (each org has one bp, so this
// equals the per-billing-profile project count).
func (s *Service) isProjectsQuotaExceeded(ctx context.Context, billingProfileID, orgID string) (bool, error) {
	var platformQuota *platformconfig.ProjectProvisioningQuota
	if s.platformcfg != nil {
		cfg, err := s.platformcfg.FindDefault(ctx)
		if err != nil {
			return false, err
		}
		if cfg != nil {
			platformQuota = cfg.ProjectProvisioningQuota
		}
	}
	platformOn := platformQuota != nil && platformQuota.Enabled
	var bpQuota *billing.ProjectProvisioningQuota
	if bp, err := s.billing.FindByID(ctx, billingProfileID); err == nil && bp != nil {
		bpQuota = bp.ProjectProvisioningQuota
	} else if err != nil {
		return false, err
	}
	// Resolve the active limit: bp override (needs platform+bp enabled) else platform default.
	limit, active := 0, false
	switch {
	case bpQuota != nil && bpQuota.Enabled && platformOn:
		limit, active = bpQuota.Limit, true
	case platformOn:
		limit, active = platformQuota.Limit, true
	}
	if !active {
		return false, nil
	}
	existing, err := s.repo.ListByOrganizationID(ctx, orgID)
	if err != nil {
		return false, err
	}
	return len(existing) >= limit, nil
}

// HiddenServices returns the service slugs the operator hides from tenants
// (platformConfiguration.hiddenServices). A read error hides nothing.
func (s *Service) HiddenServices(ctx context.Context) []string {
	if s.platformcfg == nil {
		return nil
	}
	cfg, err := s.platformcfg.FindDefault(ctx)
	if err != nil || cfg == nil {
		return nil
	}
	return cfg.HiddenServices
}

// ShowVersion says whether customers see the portal's version (platformConfiguration.branding.showVersion, on when
// unset). A read error says no: the operator may have turned it off.
func (s *Service) ShowVersion(ctx context.Context) bool {
	if s.platformcfg == nil {
		return false
	}
	cfg, err := s.platformcfg.FindDefault(ctx)
	if err != nil {
		return false
	}
	return cfg == nil || cfg.Branding == nil || cfg.Branding.ShowVersion == nil || *cfg.Branding.ShowVersion
}

// Save persists a project's fields other than its status (services from cloud bootstrap).
func (s *Service) Save(ctx context.Context, p *Project) error { return s.repo.Save(ctx, p) }

// GetProject loads a project the user can access (CanAccess). Else 404.
func (s *Service) GetProject(ctx context.Context, sub, id string) (*Project, error) {
	p, err := s.repo.FindByID(ctx, id)
	if err != nil {
		return nil, httpx.AccessUnchecked(err)
	}
	visible, err := s.CanAccess(ctx, sub, p)
	if err != nil {
		return nil, err
	}
	if !visible {
		return nil, httpx.NotFound(fmt.Sprintf("The project with id %s was not found. ", id))
	}
	return p, nil
}

// CanAccess reports whether sub can reach the project: a member of the project's organization who
// is either an explicit project member, or an OWNER/ADMIN of that organization (the same
// visibility ListForSub grants, and which the RBAC project:* on those roles already authorizes).
//
// The organization membership is required of an explicit project member too. A project membership
// is given to organization members only (AddMember), so one whose holder has left the
// organization is a leftover, and must not keep them in the project: that is how a removed member
// kept full control of the organization's projects. A project with no organization is reached by
// its members alone.
//
// The rule is rbac.Decide's. An error is the 503 of a membership that could not be read, never a no.
func (s *Service) CanAccess(ctx context.Context, sub string, p *Project) (bool, error) {
	if p == nil || sub == "" {
		return false, nil
	}
	f := rbac.Facts{Project: projectFacts(p, sub)}
	if p.OrganizationID != "" {
		m, err := s.orgRepo.FindMember(ctx, p.OrganizationID, sub)
		if err != nil {
			return false, httpx.AccessUnchecked(err)
		}
		if m != nil {
			f.OrgMember, f.Role = true, m.Role()
		}
	}
	return rbac.Decide(f, "").Visible, nil
}

// IsProjectMember reports whether sub is an explicit member of the project and still belongs to
// its organization (the gate of the project's event stream).
func (s *Service) IsProjectMember(ctx context.Context, projectID, sub string) (bool, error) {
	p, err := s.repo.FindByID(ctx, projectID)
	if err != nil {
		return false, httpx.AccessUnchecked(err)
	}
	if p == nil || !p.IsMember(sub) {
		return false, nil
	}
	return s.CanAccess(ctx, sub, p)
}

// GetProjectByID loads a project by id regardless of membership, else 404.
func (s *Service) GetProjectByID(ctx context.Context, id string) (*Project, error) {
	p, err := s.repo.FindByID(ctx, id)
	if err != nil {
		return nil, err
	}
	if p == nil {
		return nil, httpx.NotFound(fmt.Sprintf("The project with id %s was not found. ", id))
	}
	return p, nil
}

// liveProject is GetProjectByID for a write of who is in the project: one on its way out is refused.
func (s *Service) liveProject(ctx context.Context, id string) (*Project, error) {
	p, err := s.GetProjectByID(ctx, id)
	if err == nil && p.Deleting() {
		return nil, ErrProjectDeleting
	}
	return p, err
}

// ListForSub returns the projects the user is a member of, plus projects of orgs
// where the user is OWNER/ADMIN. Like CanAccess, it leaves out a project whose organization the
// user no longer belongs to.
func (s *Service) ListForSub(ctx context.Context, sub string) ([]ProjectView, error) {
	ms, err := s.orgRepo.MembersForSub(ctx, sub)
	if err != nil {
		return nil, httpx.AccessUnchecked(err)
	}
	memberOf := map[string]bool{}
	visOrgIDs := make([]string, 0, len(ms)) // org ids where sub has OWNER/ADMIN (project visibility)
	for _, m := range ms {
		memberOf[m.OrganizationID] = true
		if r := m.Role(); r == "OWNER" || r == "ADMIN" {
			visOrgIDs = append(visOrgIDs, m.OrganizationID)
		}
	}
	projects, err := s.repo.ListForMember(ctx, sub, visOrgIDs)
	if err != nil {
		return nil, httpx.AccessUnchecked(err)
	}
	views := make([]ProjectView, 0, len(projects))
	for i := range projects {
		if id := projects[i].OrganizationID; id != "" && !memberOf[id] {
			continue
		}
		views = append(views, toView(&projects[i]))
	}
	return views, nil
}

// Rename sets a new name.
func (s *Service) Rename(ctx context.Context, sub, id, name string) (*Project, error) {
	p, err := s.GetProject(ctx, sub, id)
	if err != nil {
		return nil, err
	}
	if p.Deleting() {
		return nil, ErrProjectDeleting
	}
	p.Name = name
	if err := s.repo.Save(ctx, p); err != nil {
		return nil, err
	}
	return p, nil
}

// BillingAllowsEnabled reports whether nothing on the billing side holds the project DISABLED: billing is not configured, or the
// profile that pays for it (its own, else the organization's) is ACTIVE.
func (s *Service) BillingAllowsEnabled(ctx context.Context, p *Project) (bool, error) {
	reason, _, err := s.BillingHold(ctx, p)
	return err == nil && reason == "", err
}

// BillingHold says what on the billing side holds a DISABLED project down: "" when nothing does (billing is not configured,
// or the profile that pays for it, its own else the organization's, is ACTIVE), else ReasonBillingProfileSuspended,
// ReasonBillingProfileInactive (NEW, or any other status that is not ACTIVE) or ReasonBillingProfileMissing (no profile to
// read). profileStatus is the paying profile's status when there is one.
func (s *Service) BillingHold(ctx context.Context, p *Project) (reason, profileStatus string, err error) {
	_, _, configured, err := s.billing.Configuration(ctx)
	if err != nil || !configured {
		return "", "", err
	}
	bpID := p.BillingProfileID
	if bpID == "" {
		o, err := s.orgRepo.FindByID(ctx, p.OrganizationID)
		if err != nil {
			return "", "", err
		}
		if o == nil {
			return ReasonBillingProfileMissing, "", nil
		}
		bpID = o.BillingProfileID
	}
	bp, err := s.billing.FindByID(ctx, bpID)
	switch {
	case err != nil:
		return "", "", err
	case bp == nil:
		return ReasonBillingProfileMissing, "", nil
	case bp.Status == billing.StatusActive:
		return "", bp.Status, nil
	case bp.Status == billing.StatusSuspended:
		return ReasonBillingProfileSuspended, bp.Status, nil
	}
	return ReasonBillingProfileInactive, bp.Status, nil
}

// CanScheduleDeletion is the operator route's check before it schedules a project's delete (admin.ProjectCloudOps
// .CanDelete): the deletion job runs here, and the project resolves.
func (s *Service) CanScheduleDeletion(ctx context.Context, id string) error {
	if s.noDeletionJob {
		return ErrNoDeletionJob
	}
	_, err := s.GetProjectByID(ctx, id)
	return err
}

// ScheduleDeletion marks the project for deferred deletion. The cloud-side
// deletability check is deferred.
func (s *Service) ScheduleDeletion(ctx context.Context, p *Project, _ bool) (*Project, error) {
	// The mark below is all a scheduled delete does; the deletion job's sweep does the rest once the grace is over.
	// Without that job the project would read SCHEDULED_FOR_DELETION for good (drill R4-o2 of v0.11.1).
	if s.noDeletionJob {
		return nil, ErrNoDeletionJob
	}
	if err := CheckTransition(ActionSchedule, p.Status); err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	held := p.Status
	p.StatusBeforeDeletion = held
	p.Status = StatusScheduledForDeletion
	p.ScheduledForDeletionAt = &now
	return s.SaveIfStatus(ctx, p, held)
}

// SaveIfStatus writes a status change decided on a read of status expect; a change that won meanwhile is a 409.
func (s *Service) SaveIfStatus(ctx context.Context, p *Project, expect string) (*Project, error) {
	ok, err := s.repo.SaveIfStatus(ctx, p, expect)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, errProjectChanged
	}
	return p, nil
}

// ChangeBillingProfile attaches p.BillingProfileID, a profile of the organization p was read in, to the project. A status
// change or a move to another organization that won meanwhile is a 409.
func (s *Service) ChangeBillingProfile(ctx context.Context, p *Project, expect string) error {
	ok, err := s.repo.ChangeBillingProfile(ctx, p, expect)
	if err == nil && !ok {
		err = errProjectChanged
	}
	return err
}

var errProjectChanged = httpx.NewError(http.StatusConflict, http.StatusConflict, "The project changed meanwhile. Try again")

// EnableIfDisabled enables a DISABLED project; a change that won meanwhile, or an operator's disable when the operator is not
// the one asking, is a 409.
func (s *Service) EnableIfDisabled(ctx context.Context, p *Project, byOperator bool) error {
	ok, err := s.repo.EnableIfDisabled(ctx, p, byOperator)
	if err != nil {
		return err
	}
	if !ok {
		return errProjectChanged
	}
	return nil
}

// DeleteNow flags the project for immediate deletion: the deletion job's next sweep (every
// minute) tears it down, with the grace window already over.
func (s *Service) DeleteNow(ctx context.Context, id string) (*Project, error) {
	// The flag below is all a delete-now does; the teardown is the deletion job's. Without that job the project would
	// stay DELETE_IN_PROGRESS for good, could not be cancelled, and would hold its organization (F42).
	if s.noDeletionJob {
		return nil, ErrNoDeletionJob
	}
	p, err := s.GetProjectByID(ctx, id)
	if err != nil {
		return nil, err
	}
	// DELETE_IN_PROGRESS with no schedule is a row the admin delete-now flagged before it stamped one (#76): the sweep selects
	// by the schedule, so nothing else would ever finish it. Delete-now gives it the schedule it lacks. One with a schedule
	// is the sweep's to retry and stays refused.
	if !(p.Status == StatusDeleteInProgress && p.ScheduledForDeletionAt == nil) {
		if err := CheckTransition(ActionDeleteNow, p.Status); err != nil {
			return nil, err
		}
	}
	return s.flagForDeletion(ctx, p)
}

// flagForDeletion hands the project, as read, to the deletion job's next sweep; a status change since that read is a 409.
func (s *Service) flagForDeletion(ctx context.Context, p *Project) (*Project, error) {
	expect := p.Status
	p.Status = StatusDeleteInProgress
	past := time.Now().UTC().Add(-deletionGrace)
	p.ScheduledForDeletionAt = &past
	return s.SaveIfStatus(ctx, p, expect)
}

// DeleteNowIdempotent is DeleteNow for the Admin API, where a repeat is not an error: a project the deletion job already
// has (or is only left to remove) is answered as it stands, with accepted false and nothing written. A DELETED one the
// job will not finish, because its teardown left resources or it has no schedule, is handed to the job again.
func (s *Service) DeleteNowIdempotent(ctx context.Context, id string) (p *Project, accepted bool, err error) {
	if p, err = s.GetProjectByID(ctx, id); err != nil {
		return nil, false, err
	}
	if s.noDeletionJob {
		return nil, false, ErrNoDeletionJob
	}
	if p.ScheduledForDeletionAt != nil {
		switch p.Status {
		case StatusDeleteInProgress:
			return p, false, nil
		case StatusDeleted:
			if left, err := s.repo.ResourcesLeft(ctx, id); err != nil || left == 0 {
				return p, false, err
			}
		}
	}
	p, err = s.flagForDeletion(ctx, p)
	return p, err == nil, err
}

// CancelDeletion returns a project scheduled for deletion to the status it held before.
func (s *Service) CancelDeletion(ctx context.Context, id string) (*Project, error) {
	p, err := s.GetProjectByID(ctx, id)
	if err != nil {
		return nil, err
	}
	if err := CheckTransition(ActionCancel, p.Status); err != nil {
		return nil, err
	}
	p.Status = StatusAfterCancel(p.StatusBeforeDeletion)
	p.StatusBeforeDeletion = ""
	p.ScheduledForDeletionAt = nil
	return s.SaveIfStatus(ctx, p, StatusScheduledForDeletion)
}

// AddMember adds a user to the project (with the org-membership and
// project-state validations).
func (s *Service) AddMember(ctx context.Context, projID, userSub, role string) (*Project, error) {
	p, err := s.liveProject(ctx, projID)
	if err != nil {
		return nil, err
	}
	u, err := s.users.FindBySub(ctx, userSub)
	if err != nil {
		return nil, err
	}
	if u == nil {
		return nil, httpx.NotFound("User not found with sub: " + userSub)
	}
	om, err := s.orgRepo.FindMember(ctx, p.OrganizationID, u.Sub)
	if err != nil {
		return nil, err
	}
	if om == nil {
		return nil, httpx.BadRequest("User must be a member of the organization before being added to a project")
	}
	if p.IsDisabled() {
		return nil, httpx.BadRequest("Project is suspended. Cannot add user to project")
	}
	if p.IsMember(u.Sub) {
		return nil, httpx.BadRequest("User is already added to project")
	}
	p.Memberships = append(p.Memberships, Membership{Sub: u.Sub, Role: role})
	if err := s.repo.Save(ctx, p); err != nil {
		return nil, err
	}
	return p, nil
}

// AddMemberToOrgProjects propagates a new org member onto the organization's projects:
// projectIDs==nil → ALL org projects; else the subset (400 if any id is not an org project). Each
// project the user isn't already in gets a MEMBER membership. Best-effort per project (a single
// project failure is logged, not fatal).
func (s *Service) AddMemberToOrgProjects(ctx context.Context, orgID, userSub string, projectIDs []string) error {
	projects, err := s.repo.ListByOrganizationID(ctx, orgID)
	if err != nil {
		return err
	}
	if projectIDs != nil {
		valid := map[string]bool{}
		for i := range projects {
			valid[projects[i].ID] = true
		}
		var invalid []string
		for _, id := range projectIDs {
			if !valid[id] {
				invalid = append(invalid, id)
			}
		}
		if len(invalid) > 0 {
			return httpx.BadRequest("Project IDs do not belong to this organization: " + strings.Join(invalid, ", "))
		}
		want := map[string]bool{}
		for _, id := range projectIDs {
			want[id] = true
		}
		filtered := projects[:0]
		for i := range projects {
			if want[projects[i].ID] {
				filtered = append(filtered, projects[i])
			}
		}
		projects = filtered
	}
	for i := range projects {
		if projects[i].IsMember(userSub) || projects[i].Deleting() {
			continue
		}
		if _, err := s.AddMember(ctx, projects[i].ID, userSub, RoleMember); err != nil {
			slog.Error("add org member to project failed", "project", projects[i].ID, "sub", userSub, "err", err)
		}
	}
	return nil
}

// RemoveMember removes a user from the project.
func (s *Service) RemoveMember(ctx context.Context, projID, sub string) (*Project, error) {
	p, err := s.liveProject(ctx, projID)
	if err != nil {
		return nil, err
	}
	u, err := s.users.FindBySub(ctx, sub)
	if err != nil {
		return nil, err
	}
	if u == nil {
		return nil, httpx.NotFound("User not found with sub: " + sub)
	}
	idx := -1
	for i, m := range p.Memberships {
		if m.Sub == u.Sub {
			idx = i
			break
		}
	}
	if idx < 0 {
		return nil, httpx.BadRequest("User is already removed from project")
	}
	if p.Memberships[idx].Role == RoleOwner {
		// An owner who has left the project's organization is a leftover and goes like anyone else:
		// refusing would leave the organization unable to take its own project back.
		inOrg := p.OrganizationID == ""
		if !inOrg {
			om, err := s.orgRepo.FindMember(ctx, p.OrganizationID, u.Sub)
			if err != nil {
				return nil, err
			}
			inOrg = om != nil
		}
		if inOrg {
			return nil, httpx.BadRequest("Project owner cannot be removed from project")
		}
	}
	p.Memberships = append(p.Memberships[:idx], p.Memberships[idx+1:]...)
	if err := s.repo.Save(ctx, p); err != nil {
		return nil, err
	}
	return p, nil
}

// UpdateMemberRole changes an existing project member's role. Project roles are only
// OWNER (treated as project ADMIN by RBAC) or MEMBER; it refuses an unknown role and
// won't demote the project's last remaining OWNER.
func (s *Service) UpdateMemberRole(ctx context.Context, projID, sub, role string) (*Project, error) {
	if role != RoleOwner && role != RoleMember {
		return nil, httpx.BadRequest("Role must be OWNER or MEMBER")
	}
	p, err := s.liveProject(ctx, projID)
	if err != nil {
		return nil, err
	}
	idx, owners := -1, 0
	for i, m := range p.Memberships {
		if m.Role == RoleOwner {
			owners++
		}
		if m.Sub == sub {
			idx = i
		}
	}
	if idx < 0 {
		return nil, httpx.NotFound("User is not a member of this project")
	}
	if p.Memberships[idx].Role == role {
		return p, nil
	}
	if p.Memberships[idx].Role == RoleOwner && owners <= 1 {
		return nil, httpx.BadRequest("Project must keep at least one owner")
	}
	p.Memberships[idx].Role = role
	if err := s.repo.Save(ctx, p); err != nil {
		return nil, err
	}
	return p, nil
}

// Members resolves each membership to a ProjectUser profile; members without a
// User row are skipped.
func (s *Service) Members(ctx context.Context, p *Project) ([]ProjectUser, error) {
	out := make([]ProjectUser, 0, len(p.Memberships))
	for _, m := range p.Memberships {
		u, err := s.users.FindBySub(ctx, m.Sub)
		if err != nil {
			return nil, err
		}
		if u == nil {
			continue
		}
		out = append(out, ProjectUser{
			UserID:    u.ID,
			Sub:       u.Sub,
			FirstName: u.FirstName,
			LastName:  u.LastName,
			Email:     u.Email,
			Role:      m.Role,
		})
	}
	return out, nil
}

// toMemberships maps org members to project memberships. When memberSubs is set,
// only the requester + those subs are included. Org OWNER/ADMIN map to project
// OWNER, everyone else to MEMBER.
func toMemberships(members []org.Member, requesterSub string, memberSubs []string) []Membership {
	var sel map[string]bool
	if len(memberSubs) > 0 {
		sel = map[string]bool{requesterSub: true}
		for _, s := range memberSubs {
			sel[s] = true
		}
	}
	out := make([]Membership, 0, len(members))
	for _, m := range members {
		if sel != nil && !sel[m.Sub] {
			continue
		}
		out = append(out, Membership{Sub: m.Sub, Role: mapRole(m.Role())})
	}
	return out
}

func mapRole(orgRole string) string {
	switch orgRole {
	case "OWNER", "ADMIN":
		return RoleOwner
	default:
		return RoleMember
	}
}

// toView projects a Project into a ProjectView (resourcesCount empty for now —
// the per-type cloud-resource counts land with the cloud slice).
func toView(p *Project) ProjectView {
	return ProjectView{
		ID:               p.ID,
		Name:             p.Name,
		Status:           p.Status,
		BillingProfileID: p.BillingProfileID,
		OrganizationID:   p.OrganizationID,
		Memberships:      p.Memberships,
		CreatedAt:        p.CreatedAt,
		ResourcesCount:   []ResourceCount{},

		PublicNetworksVisible: p.PublicNetworksVisible,
		GpuCapacityVisible:    p.GpuCapacityVisible,
	}
}

// MoveToOrganization moves the project to another organization: the project then pays through the
// target organization (a profile of another organization may not stay attached), and its
// memberships are brought in line with the target, since a project membership belongs to members
// of the project's organization only:
//
//   - a member who is not in the target organization is dropped;
//   - a project OWNER stays one only as the mover or as an OWNER/ADMIN of the target (a plain
//     member of the target was never given admin-level control of a project there);
//   - the mover is kept, added when they reached the project through their organization role alone,
//     with the role a creator of the project would get in the target.
//
// expect is the status the move was decided on (Repo.MoveIfStatus). Both organizations are locked: neither can be deleted
// around the move (404 for a target that is gone).
func (s *Service) MoveToOrganization(ctx context.Context, p *Project, targetOrgID, moverSub, expect string) (*Project, error) {
	err := s.orgRepo.InOrganization(ctx, targetOrgID, func(ctx context.Context) error {
		return s.moveToOrganization(ctx, p, targetOrgID, moverSub, expect)
	}, p.OrganizationID)
	if err != nil {
		return nil, err
	}
	return p, nil
}

func (s *Service) moveToOrganization(ctx context.Context, p *Project, targetOrgID, moverSub, expect string) error {
	members, err := s.orgRepo.Members(ctx, targetOrgID)
	if err != nil {
		return err
	}
	roleIn := make(map[string]string, len(members))
	for i := range members {
		roleIn[members[i].Sub] = members[i].Role()
	}
	kept := make([]Membership, 0, len(p.Memberships)+1)
	moverKept := false
	for _, m := range p.Memberships {
		orgRole, ok := roleIn[m.Sub]
		if !ok {
			continue
		}
		if m.Role == RoleOwner && m.Sub != moverSub && mapRole(orgRole) != RoleOwner {
			m.Role = RoleMember
		}
		moverKept = moverKept || m.Sub == moverSub
		kept = append(kept, m)
	}
	if orgRole, ok := roleIn[moverSub]; ok && !moverKept {
		kept = append(kept, Membership{Sub: moverSub, Role: mapRole(orgRole)})
	}
	p.Memberships = kept
	p.OrganizationID = targetOrgID
	p.BillingProfileID = ""
	ok, err := s.repo.MoveIfStatus(ctx, p, expect)
	if err == nil && !ok {
		err = errProjectChanged
	}
	return err
}
