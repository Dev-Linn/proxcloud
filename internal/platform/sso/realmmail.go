package sso

import (
	"context"
	"errors"
	"maps"

	"github.com/mutex-solutions/proxcloud/internal/platform/audit"
)

// The mail server of the customer realm, in the Keycloak ProxCloud installs (Options.Mail). It follows the
// portal's own mail settings: at API start, every 5 minutes and when an integration is saved or deleted.
// "Forgot password?" is on the sign-in page while there is one. A server somebody set in Keycloak by hand is
// told apart by what ProxCloud wrote last, and is left alone. The operators' realm is not touched: it has no
// "Forgot password?", and writing to `master` would take rights over all of Keycloak.

const (
	actionRealmMail = "sso.realm_mail_updated"
	realmMailID     = "customer"
	realmMailLock   = "sso-realm-mail"
)

// realmMail is what ProxCloud wrote to the realm last. The passwords are textcrypt: Keycloak never shows the
// one it has, so a changed one is found here.
type realmMail struct {
	Server map[string]string `json:"server"`
	Before map[string]string `json:"before,omitempty"` // the one it replaces, until Keycloak took the new one
}

// wantMail is the realm's smtpServer for the portal's mail settings, nil when the portal has none.
func (s *Service) wantMail(ctx context.Context) (map[string]string, error) {
	cfg, name, ok, err := s.opt.Mail(ctx)
	if err != nil || !ok {
		return nil, err
	}
	m := map[string]string{"host": cfg.Host, "port": cfg.Port, "from": cfg.From, "fromDisplayName": name}
	// As the portal's own mailer: TLS from the start on 465, and never a login without TLS. Keycloak has no "STARTTLS
	// if offered": on means required, so a relay without a login, often one without TLS, gets none.
	switch {
	case cfg.Port == "465":
		m["ssl"] = "true"
	case cfg.Username != "":
		m["starttls"] = "true"
	}
	if cfg.Username != "" {
		m["auth"], m["user"], m["password"] = "true", cfg.Username, cfg.Password
	}
	return m, nil
}

// realmMailOf is the realm's mail server, nil when it has none.
func realmMailOf(realm map[string]any) map[string]string {
	smtp, _ := realm["smtpServer"].(map[string]any)
	if str(smtp["host"]) == "" {
		return nil
	}
	out := map[string]string{}
	for k, v := range smtp {
		out[k] = str(v)
	}
	return out
}

// sameMail compares two mail servers but for the password, which Keycloak masks.
func sameMail(a, b map[string]string) bool {
	unset := func(k, v string) bool { return k == "password" || v == "" || v == "false" }
	a, b = maps.Clone(a), maps.Clone(b)
	maps.DeleteFunc(a, unset)
	maps.DeleteFunc(b, unset)
	return maps.Equal(a, b)
}

// wrote says whether have, the realm's mail server, is one ProxCloud wrote.
func (r *realmMail) wrote(have map[string]string) bool {
	return have != nil && (r.Server != nil && sameMail(have, r.Server) || r.Before != nil && sameMail(have, r.Before))
}

// holds says whether have, the realm's mail server, is want, written by ProxCloud and taken by Keycloak.
func (s *Service) holds(r *realmMail, have, want map[string]string) bool {
	return r.wrote(have) && r.Before == nil && sameMail(have, want) && s.crypt.Decrypt(r.Server["password"]) == want["password"]
}

// SyncMail brings the customer realm's mail server to the portal's mail settings, one API replica at a time.
func (s *Service) SyncMail(ctx context.Context) error {
	if s.opt.Mail == nil {
		return nil
	}
	_, err := s.repo.mail.DB().WithAdvisoryLock(ctx, realmMailLock, false, func() error { return s.syncMail(ctx) })
	return err
}

func (s *Service) syncMail(ctx context.Context) error {
	want, err := s.wantMail(ctx)
	if err != nil {
		return err
	}
	realm, err := s.kc.Realm(ctx)
	if err != nil {
		return err
	}
	if _, readable := realm["resetPasswordAllowed"]; !readable {
		return errors.New("sso: cannot read the customer realm's settings (view-realm): its mail server is not set")
	}
	var rec realmMail
	if _, err := s.repo.mail.Get(ctx, realmMailID, &rec); err != nil {
		return err
	}
	have := realmMailOf(realm)
	reset := realm["resetPasswordAllowed"] == true
	set := map[string]any{}
	switch {
	case have != nil && !rec.wrote(have): // set by hand
		return nil
	case want == nil:
		if have != nil {
			set["smtpServer"] = map[string]string{}
		}
		if reset {
			set["resetPasswordAllowed"] = false
		}
		if len(set) != 0 {
			if err := s.kc.UpdateRealm(ctx, realm, set); err != nil {
				return err
			}
			s.auditMail(ctx, have, nil, set)
		}
		// Forgotten, so that the same server set by hand later is not taken for ProxCloud's.
		_, err := s.repo.mail.DeleteByID(ctx, realmMailID)
		return err
	case s.holds(&rec, have, want):
		return nil
	case have == nil:
		if err := s.noStockFlow(ctx); err != nil {
			if reset { // no mail server for now, so no link either
				set["resetPasswordAllowed"] = false
				if e := s.kc.UpdateRealm(ctx, realm, set); e != nil {
					return errors.Join(err, e)
				}
				s.auditMail(ctx, nil, nil, set)
			}
			return err
		}
		if !reset { // only with the first server: an operator may turn the link off again
			set["resetPasswordAllowed"] = true
		}
	}
	// Written down before Keycloak has it: an API that stops in between still knows either server as its own.
	next := realmMail{Server: maps.Clone(want), Before: have}
	if want["password"] != "" {
		next.Server["password"] = s.crypt.Encrypt(want["password"])
	}
	delete(next.Before, "password")
	if err := s.repo.mail.Upsert(ctx, realmMailID, next); err != nil {
		return err
	}
	set["smtpServer"] = want
	if err := s.kc.UpdateRealm(ctx, realm, set); err != nil {
		return err
	}
	s.auditMail(ctx, have, want, set)
	next.Before = nil
	return s.repo.mail.Upsert(ctx, realmMailID, next)
}

// noStockFlow refuses the realm's first mail server while an organization's provider is on Keycloak's stock
// first-login flow, which would then link an existing account by a mail link.
func (s *Service) noStockFlow(ctx context.Context) error {
	reps, err := s.kc.ListIdPs(ctx)
	if err != nil {
		return err
	}
	for _, rep := range reps {
		if !forEverybody(rep) && onStockFlow(rep) {
			return errors.New("sso: no mail server is set in the customer realm while the organization provider " + str(rep["alias"]) + " uses Keycloak's stock first-login flow: run the realm job")
		}
	}
	return nil
}

func onStockFlow(rep map[string]any) bool {
	f := str(rep["firstBrokerLoginFlowAlias"])
	return f == "" || f == stockFirstLogin
}

// auditMail records a written change; the password is never part of it.
func (s *Service) auditMail(ctx context.Context, have, want map[string]string, set map[string]any) {
	ev := audit.SystemEvent()
	ev.Action, ev.ResourceType, ev.ResourceID, ev.Outcome = actionRealmMail, resourceSSO, "smtpServer", audit.OutcomeSuccess
	for _, f := range []string{"host", "port", "from", "user"} {
		if have[f] != want[f] {
			ev.Changes = append(ev.Changes, audit.PropertyChange{Field: "smtpServer." + f, OldValue: have[f], NewValue: want[f]})
		}
	}
	if v, ok := set["resetPasswordAllowed"].(bool); ok {
		ev.Changes = append(ev.Changes, audit.PropertyChange{Field: "resetPasswordAllowed", OldValue: !v, NewValue: v})
	}
	if err := s.audit.Log(ctx, ev); err != nil {
		s.log.Warn("sso: auditing the realm's mail server", "err", err)
	}
}

// mailWarning says why the realm does not have the portal's mail server from ProxCloud, for the operator's list; "" when it has.
func (s *Service) mailWarning(ctx context.Context, realm map[string]any) string {
	if s.opt.Mail == nil {
		return ""
	}
	if _, readable := realm["resetPasswordAllowed"]; !readable {
		return "" // the list says so already
	}
	want, err := s.wantMail(ctx)
	have := realmMailOf(realm)
	if err != nil || want == nil {
		return ""
	}
	var rec realmMail
	if _, err := s.repo.mail.Get(ctx, realmMailID, &rec); err != nil {
		return ""
	}
	switch {
	case s.holds(&rec, have, want):
		return ""
	case have != nil && !rec.wrote(have): // also when it equals the portal's: it does not follow the next change, and a new password shows nowhere
		return "The realm has a mail server that was set in Keycloak by hand. It does not follow the portal's (System, Integrations), also not when only the password changes: " +
			"change it in Keycloak too, or remove it from the realm to have the portal's mail server set there."
	}
	return "The portal's mail server is not in the realm yet, so a password reset sends no mail or uses the old server. ProxCloud tries again every 5 minutes. " +
		"If this stays, run the realm job, which gives the service account the right to set it (manage-realm) and the realm the first-login flow organizations' providers need, and look in the API's log."
}
