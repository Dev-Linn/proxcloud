package rbac

import (
	"encoding/json"
	"reflect"
	"testing"
)

// The code of the permission checks as it was before Decide, kept as the judge: what a person may see and do must not
// change with the function that says so.

type person struct {
	orgMember      bool
	role           string
	custom         []string // what a role that is not built in grants
	noOrganization bool
	projectRole    string // "", "MEMBER" or "OWNER"
}

func (p person) oldOrgPermission(key string) bool {
	if !p.orgMember {
		return false
	}
	if IsStaticRole(p.role) {
		return RoleHasPermission(p.role, key)
	}
	return Matches(p.custom, key)
}

func (p person) oldProjectPermission(key string) bool {
	if key == "" {
		return false
	}
	if p.projectRole == "OWNER" && (p.noOrganization || p.orgMember) {
		return RoleHasPermission(RoleAdmin, key)
	}
	return p.oldOrgPermission(key)
}

func (p person) oldCanAccess() bool {
	member := p.projectRole != ""
	if p.noOrganization {
		return member
	}
	if !p.orgMember {
		return false
	}
	return member || p.role == "OWNER" || p.role == "ADMIN"
}

func (p person) facts(project bool) Facts {
	f := Facts{}
	if p.orgMember {
		f.OrgMember, f.Role, f.Patterns = true, p.role, p.custom
		if IsStaticRole(p.role) {
			f.Patterns = RolePermissions(p.role)
		}
	}
	if project {
		f.Project = &ProjectFacts{NoOrganization: p.noOrganization, Member: p.projectRole != "", Owner: p.projectRole == "OWNER"}
	}
	return f
}

func TestDecideAnswersAsBefore(t *testing.T) {
	people := []person{{}, {noOrganization: true}}
	roles := []person{{role: RoleOwner}, {role: RoleAdmin}, {role: RoleMember}, {role: RoleBilling}, {role: ""}, {role: "NOTHING"}}
	patterns := append([]string{"*", "organization:*", "project:*", "billing_profile:*", "project:cloud_resource:*", "unknown:*"}, AllPermissions...)
	for _, p := range patterns {
		roles = append(roles, person{role: "CUSTOM", custom: []string{p}})
	}
	for _, r := range roles {
		r.orgMember = true
		people = append(people, r)
	}
	keys := append([]string{"", "iam:manage"}, AllPermissions...)
	asked := 0
	for _, who := range people {
		for _, who.projectRole = range []string{"", "MEMBER", "OWNER"} {
			for _, key := range keys {
				asked++
				got := Decide(who.facts(false), key)
				if got.Allowed != who.oldOrgPermission(key) || got.Visible != who.orgMember {
					t.Fatalf("organization, %+v, %q: %+v, before: %v", who, key, got, who.oldOrgPermission(key))
				}
				got = Decide(who.facts(true), key)
				if got.Allowed != who.oldProjectPermission(key) || got.Visible != who.oldCanAccess() {
					t.Fatalf("project, %+v, %q: %+v, before: allowed %v, visible %v", who, key, got, who.oldProjectPermission(key), who.oldCanAccess())
				}
				if got.Allowed != (got.Code == "") {
					t.Fatalf("%+v, %q: %+v: a refusal has a code and an answer has none", who, key, got)
				}
			}
		}
	}
	if asked < 2700 {
		t.Fatalf("only %d questions: the judge proves too little", asked)
	}
}

func TestRefusal(t *testing.T) {
	project, organization := &Place{ID: "p1", Name: "shop"}, &Place{ID: "o1", Name: "Example Ltd"}
	member := Facts{OrgMember: true, Role: RoleMember, Patterns: RolePermissions(RoleMember), Project: &ProjectFacts{Member: true}}

	got := Decide(member, ProjectDelete).Refusal(ProjectDelete, project, organization)
	want := Refusal{Code: "permission_missing", Permission: "project:delete", Description: "Delete projects",
		Project: project, Organization: organization, Role: "MEMBER", RoleIn: "organization", GrantedBy: []string{"OWNER", "ADMIN"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("a member: %+v, want %+v", got, want)
	}

	// An ADMIN does not hold it, so an ADMIN cannot give it.
	got = Decide(Facts{OrgMember: true, Role: RoleAdmin, Patterns: RolePermissions(RoleAdmin)}, OrganizationDelete).Refusal(OrganizationDelete, nil, organization)
	if !reflect.DeepEqual(got.GrantedBy, []string{"OWNER"}) || got.Role != RoleAdmin {
		t.Errorf("an admin: %+v", got)
	}

	// Nobody changes the role of somebody who holds more than they do: an ADMIN holds the missing key here, and not the audit.
	auditor := Facts{OrgMember: true, Role: "AUDITOR", Patterns: []string{OrganizationAudit}}
	got = Decide(auditor, OrganizationManageMembers).Refusal(OrganizationManageMembers, nil, organization)
	if !reflect.DeepEqual(got.GrantedBy, []string{"OWNER"}) {
		t.Errorf("a role outside an ADMIN's: %+v", got)
	}
	// Also when the role in the project decided.
	auditor.Project = &ProjectFacts{Member: true, Owner: true}
	if got = Decide(auditor, BillingProfileDelete).Refusal(BillingProfileDelete, project, organization); got.Code != "" {
		t.Errorf("a project OWNER holds it: %+v", got)
	}
	if got = Decide(auditor, OrganizationDelete).Refusal(OrganizationDelete, project, organization); got.RoleIn != ViaProject || !reflect.DeepEqual(got.GrantedBy, []string{"OWNER"}) {
		t.Errorf("a project OWNER: %+v", got)
	}

	// A project without an organization: its members have a role there, and nobody else to ask.
	got = Decide(Facts{Project: &ProjectFacts{NoOrganization: true, Member: true}}, ProjectDelete).Refusal(ProjectDelete, project, nil)
	want = Refusal{Code: "permission_missing", Permission: "project:delete", Description: "Delete projects", Project: project, Role: "MEMBER", RoleIn: "project"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("a member of a project without an organization: %+v, want %+v", got, want)
	}

	// In the organization and not in the project, and a stranger: the same bytes, nothing about a place they do not see.
	outside := member
	outside.Project = &ProjectFacts{}
	for _, f := range []Facts{outside, {Project: &ProjectFacts{}}, {}} {
		b, _ := json.Marshal(Decide(f, ProjectDelete).Refusal(ProjectDelete, project, organization))
		if string(b) != `{"code":"not_a_member","permission":"project:delete","description":"Delete projects"}` {
			t.Errorf("%+v: %s", f, b)
		}
	}
}
