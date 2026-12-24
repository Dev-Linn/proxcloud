//go:build integration

package integration

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/admin"
	"github.com/mutex-solutions/proxcloud/internal/platform/audit"
	"github.com/mutex-solutions/proxcloud/internal/platform/mail"
	"github.com/mutex-solutions/proxcloud/internal/platform/org"
	"github.com/mutex-solutions/proxcloud/internal/platform/sso"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
	"github.com/mutex-solutions/proxcloud/pkg/textcrypt"
)

// mailService is one API replica for the Keycloak ProxCloud installs, its log in the returned buffer.
func mailService(t *testing.T, e *ssoEnv) (*sso.Service, *bytes.Buffer) {
	t.Helper()
	kc, err := sso.NewKCAdmin(ssoIssuer, e.kc.URL+"/realms/customers", "proxcloud-idp-admin", "s")
	if err != nil {
		t.Fatal(err)
	}
	enc := textcrypt.New("test-key")
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, nil))
	return sso.NewService(sso.NewRepo(e.db), kc, enc, e.orgs, org.NewPolicy(e.orgs), e.users,
		audit.NewService(audit.NewRepo(e.db), log), e.db.C("client_api_keys"), nil, log,
		sso.Options{MainIssuer: ssoIssuer, AllowInternal: true, Mail: func(ctx context.Context) (mail.Config, string, bool, error) {
			return mail.Gateway(ctx, e.db.C("thirdPartyIntegration"), enc)
		}}), &buf
}

// setSMTP saves the SMTP integration as the operator console does; an empty host removes it.
func (e *ssoEnv) setSMTP(t *testing.T, host, password string) {
	t.Helper()
	ctx := context.Background()
	store := e.db.C("thirdPartyIntegration")
	if err := store.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DeleteMany(ctx, pgdoc.M{"thirdParty": "SMTP"}); err != nil {
		t.Fatal(err)
	}
	if host == "" {
		return
	}
	if _, err := store.InsertOne(ctx, pgdoc.M{"thirdParty": "SMTP",
		"config": pgdoc.M{"domain": host, "port": 587, "username": "relay", "fromName": "Acme, Inc.", "fromEmail": "no-reply@acme.test"},
		"secret": pgdoc.M{"password": textcrypt.New("test-key").Encrypt(password)}}); err != nil {
		t.Fatal(err)
	}
}

func (e *ssoEnv) realmNow() (host, password string, reset bool, puts int) {
	e.kc.mu.Lock()
	defer e.kc.mu.Unlock()
	smtp, _ := e.kc.realm["smtpServer"].(map[string]any)
	host, _ = smtp["host"].(string)
	password, _ = smtp["password"].(string)
	return host, password, e.kc.realm["resetPasswordAllowed"] == true, e.kc.realmPuts
}

// byHand adds settings an operator changed in Keycloak, the ones it resets when a write leaves them out.
func byHand(realm map[string]any) map[string]any {
	realm["attributes"] = map[string]any{"parRequestUriLifespan": "99", "cibaBackchannelTokenDeliveryMode": "ping",
		"cibaExpiresIn": "300", "cibaInterval": "9", "frontendUrl": "https://id.acme.test"}
	realm["oauth2DeviceCodeLifespan"], realm["oauth2DevicePollingInterval"] = 607.0, 12.0
	return realm
}

// wantRealm checks the realm's mail server and link, the writes so far, and that those left the settings of byHand.
func (e *ssoEnv) wantRealm(t *testing.T, when, host, password string, reset bool, puts int) {
	t.Helper()
	if h, p, r, n := e.realmNow(); h != host || p != password || r != reset || n != puts {
		t.Fatalf("%s: host=%q password=%q reset=%v writes=%d, want %q %q %v %d", when, h, p, r, n, host, password, reset, puts)
	}
	e.kc.mu.Lock()
	defer e.kc.mu.Unlock()
	for k, v := range byHand(map[string]any{}) {
		if e.kc.realm["attributes"] != nil && !reflect.DeepEqual(e.kc.realm[k], v) {
			t.Fatalf("%s: a write of the mail server changed %s: %v, want %v", when, k, e.kc.realm[k], v)
		}
	}
}

// The customer realm follows the portal's mail settings, and "Forgot password?" is there only with a mail server.
func TestSSORealmMailFollowsThePortal(t *testing.T) {
	e := newSSOEnv(t)
	ctx := context.Background()
	e.kc.flows = []string{"proxcloud first login", "proxcloud post login"}
	// An installation made before: the link is on, there is no mail server.
	e.kc.realm = byHand(map[string]any{"verifyEmail": false, "resetPasswordAllowed": true, "smtpServer": map[string]any{}})
	svc, log := mailService(t, e)
	sync := func(s *sso.Service) {
		t.Helper()
		if err := s.SyncMail(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if err := svc.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	e.wantRealm(t, "no mail settings", "", "", false, 1)
	sync(svc)
	e.wantRealm(t, "nothing new", "", "", false, 1)

	e.setSMTP(t, "smtp.acme.test", "first-pw")
	if err := svc.Reconcile(ctx); err != nil { // the settings of before the update, without a save
		t.Fatal(err)
	}
	e.wantRealm(t, "an integration", "smtp.acme.test", "first-pw", true, 2)
	smtp := e.kc.realm["smtpServer"].(map[string]any)
	for k, v := range map[string]any{"port": "587", "starttls": "true", "auth": "true", "user": "relay", "from": "no-reply@acme.test", "fromDisplayName": "Acme, Inc."} {
		if smtp[k] != v {
			t.Errorf("smtpServer.%s = %v, want %v", k, smtp[k], v)
		}
	}
	other, _ := mailService(t, e) // another replica, or a restart
	sync(other)
	e.wantRealm(t, "another replica", "smtp.acme.test", "first-pw", true, 2)

	e.kc.realm["resetPasswordAllowed"] = false // the operator's choice
	e.setSMTP(t, "smtp.acme.test", "second-pw")
	sync(other)
	e.wantRealm(t, "another password", "smtp.acme.test", "second-pw", false, 3)

	// Keycloak refuses the write: still ProxCloud's server, written at the next try. Also said when only the password is new.
	e.kc.realmDeny = true
	for _, c := range [][2]string{{"smtp.acme.test", "pw-refused"}, {"smtp2.acme.test", "third-pw"}} {
		e.setSMTP(t, c[0], c[1])
		if err := svc.SyncMail(ctx); err == nil {
			t.Fatal("a refused write is not an error")
		}
		if v, err := svc.PlatformList(ctx); err != nil || !slices.ContainsFunc(v.Warnings, func(s string) bool { return strings.HasPrefix(s, "The portal's mail server is not in the realm yet") }) {
			t.Fatalf("%v: no warning about the refused write: %+v %v", c, v, err)
		}
	}
	e.kc.realmDeny = false
	sync(other)
	e.wantRealm(t, "after a refused write", "smtp2.acme.test", "third-pw", false, 4)
	if v, err := svc.PlatformList(ctx); err != nil || len(v.Warnings) != 0 {
		t.Fatalf("warnings while all is well: %+v %v", v, err)
	}

	e.kc.realm["resetPasswordAllowed"] = true
	e.setSMTP(t, "", "")
	sync(svc)
	e.wantRealm(t, "integration removed", "", "", false, 5)

	// The environment counts like the integration.
	t.Setenv("PROXCLOUD_MAIL_SMTP_HOST", "env.acme.test")
	t.Setenv("PROXCLOUD_MAIL_SMTP_PORT", "465")
	t.Setenv("PROXCLOUD_MAIL_FROM", "Acme <ops@acme.test>")
	sync(svc)
	e.wantRealm(t, "environment", "env.acme.test", "", true, 6)
	smtp = e.kc.realm["smtpServer"].(map[string]any)
	if smtp["ssl"] != "true" || smtp["starttls"] != nil || smtp["auth"] != nil || smtp["from"] != "ops@acme.test" || smtp["fromDisplayName"] != "Acme" {
		t.Errorf("environment: %v", smtp)
	}
	t.Setenv("PROXCLOUD_MAIL_SMTP_PORT", "25") // no login: Keycloak would refuse a relay without STARTTLS
	sync(svc)
	e.wantRealm(t, "relay without a login", "env.acme.test", "", true, 7)
	if smtp = e.kc.realm["smtpServer"].(map[string]any); smtp["starttls"] != nil || smtp["ssl"] != nil {
		t.Errorf("relay without a login: %v", smtp)
	}

	// Each change is in the audit log; no password is there, in the log or readable in the database.
	var events []pgdoc.M
	if err := e.db.C("auditEvent").Find(ctx, pgdoc.M{"action": "sso.realm_mail_updated"}, &events); err != nil || len(events) != 7 {
		t.Fatalf("audit events: %d %v", len(events), err)
	}
	var stored string
	if err := e.db.Pool.QueryRow(ctx, `SELECT coalesce(string_agg(doc::text, ' '), '') FROM (SELECT doc FROM "auditEvent" UNION ALL SELECT doc FROM sso_realm_mail) d`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(stored+log.String(), "-pw") {
		t.Errorf("a password in the audit log, the database or the log: %s %s", stored, log)
	}
}

// A mail server set in Keycloak by hand stays, whatever the portal's settings do, and the operator is told.
func TestSSORealmMailSetByHandStays(t *testing.T) {
	e := newSSOEnv(t)
	ctx := context.Background()
	e.kc.flows = []string{"proxcloud first login", "proxcloud post login"}
	hand := func(host string) map[string]any {
		return map[string]any{"host": host, "from": "it@acme.test", "password": "hand"}
	}
	e.kc.realm = map[string]any{"verifyEmail": false, "resetPasswordAllowed": true, "smtpServer": hand("own.acme.test")}
	svc, _ := mailService(t, e)
	step := func(when, host, password string, puts int) {
		t.Helper()
		if err := svc.SyncMail(ctx); err != nil {
			t.Fatal(when, err)
		}
		e.wantRealm(t, when, host, password, true, puts)
	}
	step("no mail settings", "own.acme.test", "hand", 0)
	e.setSMTP(t, "smtp.acme.test", "pw")
	step("an integration", "own.acme.test", "hand", 0)
	if v, err := svc.PlatformList(ctx); err != nil || !slices.ContainsFunc(v.Warnings, func(s string) bool {
		return strings.HasPrefix(s, "The realm has a mail server that was set in Keycloak by hand")
	}) {
		t.Fatalf("no warning: %+v %v", v, err)
	}
	// The same server as the portal's, typed in both places: a later password reaches the portal only, so it is said.
	e.kc.realm["smtpServer"] = map[string]any{"host": "smtp.acme.test", "port": "587", "starttls": "true", "auth": "true", "user": "relay",
		"from": "no-reply@acme.test", "fromDisplayName": "Acme, Inc.", "password": "hand"}
	e.setSMTP(t, "smtp.acme.test", "new-pw")
	step("the portal's server typed by hand", "smtp.acme.test", "hand", 0)
	if v, err := svc.PlatformList(ctx); err != nil || !slices.ContainsFunc(v.Warnings, func(s string) bool {
		return strings.HasPrefix(s, "The realm has a mail server that was set in Keycloak by hand")
	}) {
		t.Fatalf("no warning about the portal's server typed by hand: %+v %v", v, err)
	}
	e.kc.realm["smtpServer"] = hand("own.acme.test")
	e.setSMTP(t, "", "")
	step("integration removed", "own.acme.test", "hand", 0)

	// Taken out of Keycloak: the portal's goes in. Edited there later: by hand again.
	e.setSMTP(t, "smtp.acme.test", "pw")
	e.kc.realm["smtpServer"] = map[string]any{}
	step("cleared by hand", "smtp.acme.test", "pw", 1)
	e.kc.realm["smtpServer"].(map[string]any)["replyTo"] = "help@acme.test"
	e.setSMTP(t, "smtp2.acme.test", "pw")
	step("edited by hand", "smtp.acme.test", "pw", 1)
}

// What must never be written: a Keycloak of the operator's own, a realm that cannot be read, settings that
// cannot be read, and a first mail server while an organization's provider would link accounts by mail.
func TestSSORealmMailLeftAlone(t *testing.T) {
	e := newSSOEnv(t)
	ctx := context.Background()
	e.setSMTP(t, "smtp.acme.test", "pw")
	e.kc.realm = byHand(map[string]any{"verifyEmail": false, "resetPasswordAllowed": true, "smtpServer": map[string]any{}})
	if err := e.svc.Reconcile(ctx); err != nil { // no Options.Mail
		t.Fatal(err)
	}
	e.wantRealm(t, "a Keycloak of the operator's own", "", "", true, 0)

	svc, _ := mailService(t, e)
	e.kc.instances["org-aaaaaaaaaaaa"] = handMade("org-aaaaaaaaaaaa", "oidc", nil)
	if err := svc.SyncMail(ctx); err == nil {
		t.Error("a mail server beside the stock first-login flow is not refused")
	}
	e.wantRealm(t, "stock flow: no mail server, no link", "", "", false, 1)
	delete(e.kc.instances, "org-aaaaaaaaaaaa")

	readable := e.kc.realm
	e.kc.realm = map[string]any{"realm": "customers"}
	if err := svc.SyncMail(ctx); err == nil {
		t.Error("an unreadable realm is not an error")
	}
	e.wantRealm(t, "unreadable realm", "", "", false, 1)
	e.kc.realm = readable

	if err := svc.SyncMail(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := e.db.Pool.Exec(ctx, `UPDATE "thirdPartyIntegration" SET doc = jsonb_set(doc, '{config}', '"broken"')`); err != nil {
		t.Fatal(err)
	}
	if err := svc.SyncMail(ctx); err == nil {
		t.Error("unreadable mail settings are not an error")
	}
	e.wantRealm(t, "unreadable mail settings", "smtp.acme.test", "pw", true, 2)
}

// Several replicas and saves at once end with the last settings, still known as ProxCloud's.
func TestSSORealmMailConcurrent(t *testing.T) {
	e := newSSOEnv(t)
	ctx := context.Background()
	e.kc.realm = map[string]any{"verifyEmail": false, "resetPasswordAllowed": false}
	a, _ := mailService(t, e)
	b, _ := mailService(t, e)
	for _, host := range []string{"one.acme.test", "two.acme.test", "three.acme.test"} {
		e.setSMTP(t, host, "pw")
		var wg sync.WaitGroup
		for _, s := range []*sso.Service{a, b, a, b} {
			wg.Go(func() {
				if err := s.SyncMail(ctx); err != nil {
					t.Error(err)
				}
			})
		}
		wg.Wait()
		if h, _, _, _ := e.realmNow(); h != host {
			t.Fatalf("host %q, want %q", h, host)
		}
	}
	if _, _, _, puts := e.realmNow(); puts != 3 {
		t.Errorf("%d writes for 3 changes", puts)
	}
}

// Saving, changing and deleting an integration tells the realm at once, not only in the 5-minute loop.
func TestIntegrationChangeRunsHook(t *testing.T) {
	db := freshPG(t)
	const iss, cid = "test-iss", "test-cid"
	h := admin.NewHandler(admin.NewRepo(db), nil, nil, nil, nil, nil, nil, nil, nil, nil, "", iss, cid)
	calls := 0
	h.SetIntegrationsChanged(func() { calls++ })
	r := chi.NewRouter()
	h.Routes(r)
	rc := &httpx.RequestContext{Sub: "admin-sub", Issuer: iss, Azp: cid}
	w := doAdmin(r, rc, http.MethodPost, "/admin/integrations", `{"thirdParty":"SMTP","config":{"domain":"a"}}`)
	id, _ := dataOf(t, w)["id"].(string)
	for _, c := range [][2]string{{http.MethodPut, `{"thirdParty":"SMTP","config":{"domain":"b"}}`}, {http.MethodDelete, ""}} {
		if w := doAdmin(r, rc, c[0], "/admin/integrations/"+id, c[1]); w.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", c[0], w.Code, w.Body)
		}
	}
	if calls != 3 {
		t.Errorf("the hook ran %d times for 3 changes", calls)
	}
}
