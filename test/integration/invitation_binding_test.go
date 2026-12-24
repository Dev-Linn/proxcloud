//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/platform/org"
	"github.com/mutex-solutions/proxcloud/internal/platform/project"
	"github.com/mutex-solutions/proxcloud/internal/platform/rbac"
	"github.com/mutex-solutions/proxcloud/internal/platform/user"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
)

// provenAs makes an account whose address the identity provider has verified.
func (f *authzFixture) provenAs(sub, email string) {
	f.t.Helper()
	now := time.Now().UTC()
	mustInsert(f.t, f.db, "users", user.User{Sub: sub, Email: email, EmailConfirmedAt: &now})
}

// sendInvite posts an invitation as sub and answers its token, read from the link in the answer.
func (f *authzFixture) sendInvite(sub, path, body string) string {
	f.t.Helper()
	code, out := f.do(sub, http.MethodPost, path, body)
	var env struct {
		Data struct {
			InviteURL string `json:"inviteUrl"`
		} `json:"data"`
	}
	if code != http.StatusAccepted || json.Unmarshal([]byte(out), &env) != nil {
		f.t.Fatalf("invite %s %s as %s: %d %s", path, body, sub, code, out)
	}
	_, token, ok := strings.Cut(env.Data.InviteURL, "invite-token=")
	if !ok {
		f.t.Fatalf("no token in %s", out)
	}
	return token
}

// joinedOf reads sub's row of the organization's member list as an owner sees it.
func (f *authzFixture) joinedOf(owner, orgID, sub string) *org.Joined {
	f.t.Helper()
	code, out := f.do(owner, http.MethodGet, "/organizations/"+orgID+"/members", "")
	var env struct {
		Data []org.MemberDto `json:"data"`
	}
	if code != http.StatusOK || json.Unmarshal([]byte(out), &env) != nil {
		f.t.Fatalf("members: %d %s", code, out)
	}
	for _, m := range env.Data {
		if m.Sub == sub {
			return m.Joined
		}
	}
	f.t.Fatalf("%s is not in the member list: %s", sub, out)
	return nil
}

// P1 of v0.15.0: an invitation binds to the proven address that accepts it, both kinds alike.
func TestInvitationBindsToTheProvenAddress(t *testing.T) {
	f := newAuthzFixture(t)
	ctx := context.Background()
	o := f.org("acme", map[string]string{"owner": rbac.RoleOwner, "alice": rbac.RoleMember})
	p, err := f.projects.Insert(ctx, &project.Project{Name: "p", Status: project.StatusEnabled, OrganizationID: o,
		Memberships: []project.Membership{{Sub: "alice", Role: project.RoleOwner}}})
	if err != nil {
		t.Fatal(err)
	}
	orgInvite := func(email string) string {
		return f.sendInvite("owner", "/organizations/"+o+"/member", `{"email":"`+email+`","role":"MEMBER"}`)
	}
	projectInvite := func(sender, email string) string {
		return f.sendInvite(sender, "/project-invites/invite", `{"email":"`+email+`","projectId":"`+p.ID+`"}`)
	}
	inProject := func(sub string) bool { return f.project(p.ID).IsMember(sub) }

	t.Run("a proven account accepts both kinds, and the member list says how it signed in", func(t *testing.T) {
		// D2: an address Google vouched for once counts as proven; the inviter sees who accepted and how.
		f.person("kate", "liam")
		token := orgInvite("kate@example.invalid")
		if code, out := f.doRC(&httpx.RequestContext{Sub: "kate", IdP: "google"}, http.MethodPost, "/organization-invites/accept/"+token, ""); code != http.StatusAccepted {
			t.Fatalf("accept: %d %s", code, out)
		}
		if j := f.joinedOf("owner", o, "kate"); j == nil || j.Invitation != "organization" || j.Method != "google" || j.InvitedBy != "owner" {
			t.Fatalf("kate joined %+v", j)
		}
		token = projectInvite("alice", "liam@example.invalid")
		f.want("liam", http.MethodPost, "/project-invites/accept/"+token, "", http.StatusAccepted)
		if !inProject("liam") || f.role(o, "liam") != rbac.RoleMember {
			t.Fatalf("liam: project %v, organization %q", inProject("liam"), f.role(o, "liam"))
		}
		if j := f.joinedOf("owner", o, "liam"); j == nil || j.Invitation != "project" || j.Method != "local" || j.InvitedBy != "alice" {
			t.Fatalf("liam joined %+v", j)
		}
	})

	t.Run("an operator-console invitation records no sender", func(t *testing.T) {
		// The console passes the invitee as the user (admin user-create, project manager).
		f.person("rita")
		rita := &user.User{Sub: "rita", Email: "rita@example.invalid"}
		if err := f.invites.InviteToProject(ctx, rita, rita.Email, p.ID); err != nil {
			t.Fatal(err)
		}
		code, out := f.do("rita", http.MethodGet, "/project-invites/mine", "")
		var env struct {
			Data []struct {
				Token string `json:"token"`
			} `json:"data"`
		}
		if code != http.StatusOK || json.Unmarshal([]byte(out), &env) != nil || len(env.Data) != 1 {
			t.Fatalf("mine: %d %s", code, out)
		}
		f.want("rita", http.MethodPost, "/project-invites/accept/"+env.Data[0].Token, "", http.StatusAccepted)
		if j := f.joinedOf("owner", o, "rita"); j == nil || j.Invitation != "project" || j.InvitedBy != "" {
			t.Fatalf("rita joined %+v", j)
		}
	})

	t.Run("an unproven account and the token of a claimed-only address are refused", func(t *testing.T) {
		mustInsert(t, f.db, "users", user.User{Sub: "claimer", Email: "nora@example.invalid"})
		orgToken, projToken := orgInvite("nora@example.invalid"), projectInvite("alice", "nora@example.invalid")
		for _, path := range []string{"/organization-invites/", "/organization-invites/accept/", "/project-invites/", "/project-invites/accept/"} {
			method := http.MethodGet
			if strings.HasSuffix(path, "accept/") {
				method = http.MethodPost
			}
			token := orgToken
			if strings.HasPrefix(path, "/project") {
				token = projToken
			}
			if code, out := f.do("claimer", method, path+token, ""); code != http.StatusForbidden {
				t.Fatalf("%s as an unproven account: %d %s", path, code, out)
			}
		}
		if code, out := f.do("claimer", http.MethodGet, "/project-invites/mine", ""); code != http.StatusOK || strings.Contains(out, projToken) {
			t.Fatalf("an unproven account lists the invitation: %d %s", code, out)
		}
		// Another proven account holding the link: refused, the address masked.
		f.person("other")
		code, out := f.do("other", http.MethodPost, "/project-invites/accept/"+projToken, "")
		if code != http.StatusForbidden || !strings.Contains(out, "n***@example.invalid") || strings.Contains(out, "nora@") {
			t.Fatalf("another account: %d %s", code, out)
		}
		if f.role(o, "claimer") != "" || f.role(o, "other") != "" || inProject("claimer") || inProject("other") {
			t.Fatal("someone joined on another's invitation")
		}
	})

	t.Run("ASCII case matches; non-ASCII case and look-alikes do not", func(t *testing.T) {
		f.person("mixed")
		f.want("mixed", http.MethodPost, "/project-invites/accept/"+projectInvite("alice", "Mixed@Example.INVALID "), "", http.StatusAccepted)
		if !inProject("mixed") {
			t.Fatal("an invitation in another ASCII case did not reach its address")
		}
		for sub, pair := range map[string][2]string{
			"kelvin":   {"\u212aate2@example.invalid", "kate2@example.invalid"},      // the Kelvin sign folds to "k" in Unicode
			"cyrillic": {"k\u0430te3@example.invalid", "kate3@example.invalid"},      // a Cyrillic a
			"accent":   {"\u00c9mile@example.invalid", "\u00e9mile@example.invalid"}, // case of a non-ASCII letter
			"nbsp":     {"hal@example.invalid\u00a0", "hal@example.invalid"},         // a non-ASCII space is a byte of the address
		} {
			f.provenAs(sub, pair[0])
			token := orgInvite(pair[1])
			if code, out := f.do(sub, http.MethodGet, "/organization-invites/mine", ""); code != http.StatusOK || strings.Contains(out, token) {
				t.Fatalf("%s lists the invitation of %s: %d %s", pair[0], pair[1], code, out)
			}
			f.want(sub, http.MethodPost, "/organization-invites/accept/"+token, "", http.StatusForbidden)
			f.want(sub, http.MethodPost, "/project-invites/accept/"+projectInvite("alice", pair[1]), "", http.StatusForbidden)
			if f.role(o, sub) != "" || inProject(sub) {
				t.Fatalf("%s joined on the invitation of %s", pair[0], pair[1])
			}
		}
	})

	t.Run("a sender who lost the right: refused, and nothing is half-joined", func(t *testing.T) {
		f.person("omar", "pia")
		token := projectInvite("alice", "omar@example.invalid")
		pr := f.project(p.ID)
		pr.Memberships = append(membershipsBut(pr, "alice"), project.Membership{Sub: "alice", Role: project.RoleMember})
		if err := f.projects.Save(ctx, pr); err != nil {
			t.Fatal(err)
		}
		f.want("omar", http.MethodPost, "/project-invites/accept/"+token, "", http.StatusForbidden)
		if f.role(o, "omar") != "" || inProject("omar") {
			t.Fatal("joined on the invitation of someone who can no longer send it")
		}
		// The project refuses the join (suspended): the organization membership goes with it.
		token = projectInvite("owner", "pia@example.invalid")
		pr = f.project(p.ID)
		pr.Status = project.StatusDisabled
		if ok, err := f.projects.SaveIfStatus(ctx, pr, project.StatusEnabled); err != nil || !ok {
			t.Fatal(ok, err)
		}
		f.want("pia", http.MethodPost, "/project-invites/accept/"+token, "", http.StatusBadRequest)
		if f.role(o, "pia") != "" || inProject("pia") {
			t.Fatalf("half-joined: organization %q, project %v", f.role(o, "pia"), inProject("pia"))
		}
		pr = f.project(p.ID)
		pr.Status = project.StatusEnabled
		if ok, err := f.projects.SaveIfStatus(ctx, pr, project.StatusDisabled); err != nil || !ok {
			t.Fatal(ok, err)
		}
	})

	t.Run("TD3: under require-SSO an outside address takes organization:manage_members", func(t *testing.T) {
		required := false
		f.invites.SetSSORule(func(_ context.Context, orgID, email string) (bool, error) {
			return required && orgID == o && !strings.HasSuffix(email, "@example.invalid"), nil
		})
		defer f.invites.SetSSORule(nil)
		pr := f.project(p.ID)
		pr.Memberships = append(membershipsBut(pr, "alice"), project.Membership{Sub: "alice", Role: project.RoleOwner})
		if err := f.projects.Save(ctx, pr); err != nil {
			t.Fatal(err)
		}
		f.provenAs("ext", "ext@gmail.example")
		before := projectInvite("alice", "ext@gmail.example") // sent before the organization required SSO
		required = true
		send := func(sender, email string) int {
			code, _ := f.do(sender, http.MethodPost, "/project-invites/invite", `{"email":"`+email+`","projectId":"`+p.ID+`"}`)
			return code
		}
		if code := send("alice", "x@gmail.example"); code != http.StatusForbidden {
			t.Fatalf("a project owner invites an outside address: %d", code)
		}
		if _, body := f.do("alice", http.MethodPost, "/project-invites/invite", `{"email":"x@gmail.example","projectId":"`+p.ID+`"}`); !strings.Contains(body, "requires single sign-on") || !strings.Contains(body, `"permission":"organization:manage_members"`) {
			t.Fatalf("the refusal does not say why and which permission is missing: %s", body)
		}
		if code := send("alice", "q@example.invalid"); code != http.StatusAccepted {
			t.Fatalf("a project owner invites an address of the organization: %d", code)
		}
		if code := send("owner", "x@gmail.example"); code != http.StatusAccepted {
			t.Fatalf("an organization owner invites an outside address: %d", code)
		}
		// Checked again at accept: alice's earlier invitation no longer admits.
		f.want("ext", http.MethodPost, "/project-invites/accept/"+before, "", http.StatusForbidden)
		if f.role(o, "ext") != "" || inProject("ext") {
			t.Fatal("an outside address joined on a project owner's invitation under require-SSO")
		}
	})

	t.Run("token lookups are rate limited per account", func(t *testing.T) {
		f.person("busy")
		for i := 0; i < org.InviteLookupsPerMinute; i++ {
			f.want("busy", http.MethodGet, "/organization-invites/no-such-token", "", http.StatusOK)
		}
		f.want("busy", http.MethodGet, "/organization-invites/no-such-token", "", http.StatusTooManyRequests)
		for i := 0; i < org.InviteLookupsPerMinute; i++ {
			f.want("busy", http.MethodPost, "/project-invites/decline/no-such-token", "", http.StatusAccepted)
		}
		f.want("busy", http.MethodPost, "/project-invites/decline/no-such-token", "", http.StatusTooManyRequests)
	})
}

func membershipsBut(p *project.Project, sub string) []project.Membership {
	var out []project.Membership
	for _, m := range p.Memberships {
		if m.Sub != sub {
			out = append(out, m)
		}
	}
	return out
}
