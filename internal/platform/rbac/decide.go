package rbac

// Facts is all a decision needs to know about one person, read by the caller. A read that failed is an error of the
// caller (httpx.AccessUnchecked), never a Facts with less in it.
type Facts struct {
	// OrgMember: the person is a member of the organization, which for a question about a project is the project's.
	OrgMember bool
	Role      string   // their role there
	Patterns  []string // what that role grants
	// Project is set when the question is about a project.
	Project *ProjectFacts
}

// ProjectFacts is what the project itself says about the person.
type ProjectFacts struct {
	NoOrganization bool // the project belongs to no organization, so it is reached by its members alone
	Member         bool // an entry in the project, whatever its role
	Owner          bool // an entry with the role OWNER
}

// Where the role that decided was found (Decision.Via).
const (
	ViaOrganization = "organization"
	ViaProject      = "project"
	ViaPlatform     = "platform" // an operator's role; not decided here, only named in a Refusal
)

// Why something is not allowed (Decision.Code, and errors.details.code of the 403).
const (
	CodeNotMember         = "not_a_member"       // the person does not see the place: whoever is outside gets this one code
	CodePermissionMissing = "permission_missing" // the role they have does not hold the key
)

// Decision is the answer about one key. Visible and Allowed are two questions: a role of the organization may hold a
// project key for somebody who is not in the project and does not see it.
type Decision struct {
	Visible bool
	Allowed bool
	Code    string // why Allowed is false; "" when it is true
	Role    string // the role that decided, "" without one
	Via     string // where that role was found

	held []string // what the person's role in the organization grants, also when a project role decided (Refusal)
}

// Decide is the one place that says what a person may see and do. Pure: the same facts give the same answer.
//
//   - A project role counts only while its holder is a member of the project's organization: the entry is removed with
//     the organization membership (org.Repo.RemoveMemberChecked), and this is what holds when one was left behind
//     anyway. A project with no organization has no membership to lose.
//   - A project OWNER holds what an ADMIN holds, whatever their role in the organization; for anybody else the role in
//     the organization decides.
//   - A project is visible to the people in it and to an OWNER or ADMIN of its organization.
//
// Not decided here: which of the visible projects a list holds (project.Service.ListForSub reads them by the same rule), and
// who may give a role to whom (Covers, org.Policy).
func Decide(f Facts, key string) Decision {
	var d Decision
	var granted []string
	if f.OrgMember {
		d.Role, d.Via, d.held, granted = f.Role, ViaOrganization, f.Patterns, f.Patterns
		d.Visible = f.Project == nil || f.Project.Member || f.Role == RoleOwner || f.Role == RoleAdmin
	}
	if p := f.Project; p != nil {
		if p.NoOrganization {
			if d.Visible = p.Member; d.Visible {
				d.Role, d.Via = RoleMember, ViaProject // the role of its members grants nothing by itself
			}
		}
		if p.Owner && (p.NoOrganization || f.OrgMember) {
			d.Role, d.Via, granted = RoleOwner, ViaProject, staticRolePermissions[RoleAdmin]
		}
	}
	d.Allowed = Matches(granted, key)
	switch {
	case d.Allowed:
	case !d.Visible:
		d.Code = CodeNotMember
	default:
		d.Code = CodePermissionMissing
	}
	return d
}

// Place names a project or an organization in a Refusal.
type Place struct {
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
}

// Refusal is errors.details of the 403 for a missing permission: what is missing, where, and what the caller holds. It says
// which roles can give it and never who holds them. The name of a place is what its members see everywhere else.
type Refusal struct {
	Code         string   `json:"code"`
	Permission   string   `json:"permission"`
	Description  string   `json:"description,omitempty"`
	Project      *Place   `json:"project,omitempty"`
	Organization *Place   `json:"organization,omitempty"`
	Role         string   `json:"role,omitempty"`      // the caller's own
	RoleIn       string   `json:"roleIn,omitempty"`    // where they have it: organization, project or platform
	GrantedBy    []string `json:"grantedBy,omitempty"` // the built-in roles of the organization whose holders can give it to the caller
}

// Refusal explains a decision that is not Allowed. Somebody who may not see the place learns nothing about it: only the
// key they asked for. project is nil for a question about the organization itself.
func (d Decision) Refusal(key string, project, organization *Place) Refusal {
	r := Refusal{Code: d.Code, Permission: key, Description: Description(key)}
	if !d.Visible {
		return r
	}
	r.Project, r.Organization, r.Role, r.RoleIn = project, organization, d.Role, d.Via
	if organization != nil {
		for _, role := range []string{RoleOwner, RoleAdmin} {
			// Nobody gives more than they hold, nor changes the role of somebody who holds more (org.Policy.RequireRoleWithinOwn).
			if own := staticRolePermissions[role]; Matches(own, key) && Covers(own, d.held) {
				r.GrantedBy = append(r.GrantedBy, role)
			}
		}
	}
	return r
}
