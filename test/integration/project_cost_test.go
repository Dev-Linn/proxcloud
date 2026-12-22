//go:build integration

package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/org"
	"github.com/mutex-solutions/proxcloud/internal/platform/project"
	"github.com/mutex-solutions/proxcloud/internal/platform/rbac"
)

func TestProjectCostOutstandingAmount(t *testing.T) {
	f := newAuthzFixture(t)
	ctx := context.Background()
	orgID := f.org("Example", map[string]string{"owner": rbac.RoleOwner})
	if _, err := f.orgs.InsertRole(ctx, &org.Role{
		OrganizationID: orgID, Name: "READER", Permissions: []string{rbac.ProjectCloudResourceRead},
	}); err != nil {
		t.Fatal(err)
	}
	f.person("reader")
	if _, err := f.orgs.AddMember(ctx, orgID, "reader", "READER"); err != nil {
		t.Fatal(err)
	}
	mustInsert(t, f.db, "billingConfiguration", pgdoc.M{"baseCurrency": "USD"})
	for _, profile := range []string{"clear", "owes", "unreadable"} {
		mustInsert(t, f.db, "billingProfile", pgdoc.M{"_id": profile, "currency": "USD"})
	}
	mustInsert(t, f.db, "bill", pgdoc.M{"billingProfileId": "owes", "status": "SENT", "items": []pgdoc.M{{"netAmount": 50}}})
	mustInsert(t, f.db, "bill", pgdoc.M{"billingProfileId": "unreadable", "status": "SENT", "items": "not a list"})
	payingOrg := f.org("Paying organization", map[string]string{"owner": rbac.RoleOwner})
	brokenOrg := f.org("Unreadable organization", map[string]string{"owner": rbac.RoleOwner})
	for id, fields := range map[string]pgdoc.M{
		payingOrg: {"billingProfileId": "owes"},
		brokenOrg: {"billingProfileId": "owes", "name": 42},
	} {
		if ok, err := f.db.C("organization").SetByID(ctx, id, fields, nil); err != nil || !ok {
			t.Fatalf("set organization fixture %s: updated = %v, err = %v", id, ok, err)
		}
	}

	for _, tc := range []struct {
		name, sub, organization, profile, want, warning string
	}{
		{name: "no organization or billing profile", sub: "owner", want: "0"},
		{name: "organization has no billing profile", sub: "owner", organization: orgID, want: "0"},
		{name: "zero due", sub: "owner", organization: orgID, profile: "clear", want: "0"},
		{name: "project billing profile takes precedence", sub: "owner", organization: payingOrg, profile: "clear", want: "0"},
		{name: "project billing profile does not need organization lookup", sub: "owner", organization: brokenOrg, profile: "owes", want: "50"},
		{name: "organization amount due", sub: "owner", organization: payingOrg, want: "50"},
		{name: "organization read error", sub: "owner", organization: brokenOrg, warning: "read paying organization"},
		{name: "without billing profile read", sub: "reader", organization: orgID, profile: "owes"},
		{name: "bill read error", sub: "owner", organization: orgID, profile: "unreadable", warning: "read outstanding amount"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			role := project.RoleMember
			if tc.organization == "" {
				role = project.RoleOwner
			}
			p, err := f.projects.Insert(ctx, &project.Project{
				Name: tc.name, Status: project.StatusEnabled, OrganizationID: tc.organization, BillingProfileID: tc.profile,
				Memberships: []project.Membership{{Sub: tc.sub, Role: role}},
			})
			if err != nil {
				t.Fatal(err)
			}
			var logs bytes.Buffer
			if tc.warning != "" {
				previous := slog.Default()
				slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
				t.Cleanup(func() { slog.SetDefault(previous) })
			}

			status, body := f.do(tc.sub, http.MethodGet, "/project/"+p.ID+"/cost-info", "")
			if status != http.StatusOK {
				t.Fatalf("GET cost-info: %d %s", status, body)
			}
			var reply struct {
				Data map[string]json.RawMessage `json:"data"`
			}
			if err := json.Unmarshal([]byte(body), &reply); err != nil || reply.Data == nil {
				t.Fatalf("missing cost-info data: %s (%v)", body, err)
			}
			if got := string(reply.Data["dueAmount"]); got != tc.want {
				t.Errorf("dueAmount = %q, want %q (empty means omitted)", got, tc.want)
			}
			// The figures of the same reads: sent with the due amount, left out with it.
			for _, k := range []string{"balance", "currentMonthCosts", "projects", "billingProfileCostInfo", "payableAmount"} {
				if _, sent := reply.Data[k]; sent != (tc.want != "") {
					t.Errorf("%s sent = %v, want %v", k, sent, tc.want != "")
				}
			}
			if tc.warning != "" {
				for _, part := range []string{"level=WARN", tc.warning, "project=" + p.ID, "cannot unmarshal"} {
					if !strings.Contains(logs.String(), part) {
						t.Errorf("log missing %q: %s", part, &logs)
					}
				}
			}
		})
	}
}
