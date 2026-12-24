// Package user is the domain User: the tenant principal, keyed by `sub`.
// Backed by the `users` collection with get-or-create-by-sub semantics, so
// every authed request resolves to (and, on first sight, creates) a User row.
package user

import (
	"context"
	"encoding/json"
	"net/mail"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
)

// Identity is one federated/OIDC identity attached to a user.
type Identity struct {
	Sub    string         `json:"sub"`
	Issuer string         `json:"issuer"`
	Claims map[string]any `json:"claims,omitempty"`
}

// User is a document in the `users` collection. Money-free, so no money fields here.
type User struct {
	ID               string         `json:"id,omitempty"`
	Sub              string         `json:"sub"`
	ModelVersion     int            `json:"modelVersion"`
	Consent          []string       `json:"consent"`
	CustomInfo       map[string]any `json:"customInfo"`
	FirstName        string         `json:"firstName,omitempty"`
	LastName         string         `json:"lastName,omitempty"`
	Email            string         `json:"email,omitempty"`
	EmailConfirmedAt *time.Time     `json:"emailConfirmedAt,omitempty"`
	SSOAlias         string         `json:"ssoAlias,omitempty"` // the org IdP this person belongs to; no other IdP may reach this account. Read it through OrgAlias
	Tags             []string       `json:"tags,omitempty"`
	Identities       []Identity     `json:"identities,omitempty"`
	Metadata         map[string]any `json:"metadata,omitempty"`
	CreatedAt        *time.Time     `json:"createdAt,omitempty"`
	UpdatedAt        *time.Time     `json:"updatedAt,omitempty"`
}

// MarshalJSON serializes the User: consent + customInfo are
// ALWAYS present (empty [] / {}, never null/omitted) and a computed `language`
// field is added (RO if customInfo.lang == ro-ro, else EN).
func (u User) MarshalJSON() ([]byte, error) {
	type alias User
	a := alias(u)
	if a.Consent == nil {
		a.Consent = []string{}
	}
	if a.CustomInfo == nil {
		a.CustomInfo = map[string]any{}
	}
	return json.Marshal(&struct {
		alias
		Language string `json:"language"`
	}{a, computeLanguage(a.CustomInfo)})
}

// FullName returns the trimmed "first last", or email when blank.
func (u *User) FullName() string {
	full := strings.TrimSpace(u.FirstName + " " + u.LastName)
	if full == "" {
		return u.Email
	}
	return full
}

func computeLanguage(ci map[string]any) string {
	if ci != nil {
		if v, ok := ci["lang"].(string); ok && strings.EqualFold(v, "ro-ro") {
			return "RO"
		}
	}
	return "EN"
}

// Claims is the minimal principal info extracted from a validated token.
type Claims struct {
	Sub           string
	Email         string
	EmailVerified bool // the IdP's email_verified claim
	GivenName     string
	FamilyName    string
	Issuer        string
	IdP           string // alias of the identity provider the session came through, an organization's or the realm's
}

// OrgIdPPrefix starts every alias ProxCloud issues for an organization's identity provider
// (internal/platform/sso). The namespace is the product's: an identity provider the operator adds
// to the realm for everybody must not use it, and is never taken for one that does.
const OrgIdPPrefix = "org-"

// OrgAlias returns the alias when it is an organization's, else "". Only an organization's provider
// binds an account (SSOAlias): a provider of the realm belongs to nobody, so its alias is never
// stored, and a row where an older version stored one reads as not bound.
func OrgAlias(alias string) string {
	if strings.HasPrefix(alias, OrgIdPPrefix) {
		return alias
	}
	return ""
}

// NormalEmail is the one form two addresses are compared in, an invitation's and an account's:
// ASCII white space trimmed, ASCII letters in lower case, every other byte as it is. No dot or plus
// rewriting, no Unicode case folding (it would map the Kelvin sign onto a plain "k"), and no trimming
// of a non-ASCII space such as U+00A0, which would make "a@b\u00a0" the address "a@b".
func NormalEmail(s string) string {
	b := []byte(strings.Trim(s, " \t\n\v\f\r"))
	for i, c := range b {
		if 'A' <= c && c <= 'Z' {
			b[i] = c + ('a' - 'A')
		}
	}
	return string(b)
}

// MaxAddress is the longest address, in bytes: the shipped identity provider's limit on a user's email
// (deploy/compose/keycloak-config/clients.json, the "email" attribute's "length" validation).
const MaxAddress = 255

// IsAddress reports whether s is one bare address: it parses as one (a local part and a domain, neither empty), with no
// display name, no text around it and no white space, in at most MaxAddress bytes. A domain without a dot, as an
// internal mail domain has, is one.
func IsAddress(s string) bool {
	if len(s) > MaxAddress {
		return false
	}
	a, err := mail.ParseAddress(s)
	return err == nil && a.Name == "" && a.Address == s && strings.IndexFunc(s, unicode.IsSpace) < 0
}

// ProvenEmail is the address the account's invitations are matched on: blank, which matches
// nothing, until the identity provider has verified it.
func (u *User) ProvenEmail() string {
	if !u.EmailVerified() {
		return ""
	}
	return NormalEmail(u.Email)
}

// MaskEmail keeps the first character of the local part and the domain: k***@example.com.
func MaskEmail(s string) string {
	at := strings.LastIndexByte(s, '@')
	if at <= 0 {
		return "***"
	}
	_, n := utf8.DecodeRuneInString(s)
	return s[:n] + "***" + s[at:]
}

// MayTakeInvitation is nil when the account may take an invitation sent to invited: its proven
// address is the invited one. The token alone admits nobody. The refusal masks the address.
func (u *User) MayTakeInvitation(invited string) error {
	if !u.EmailVerified() {
		return httpx.Forbidden("Verify your email address before accepting an invitation")
	}
	if u.ProvenEmail() != NormalEmail(invited) {
		return httpx.Forbidden("This invitation was sent to " + MaskEmail(invited) + ". Sign in with that address to accept it.")
	}
	return nil
}

// SignInMethod names how a request signed in, for the audit log and the member list: the alias of
// the provider the session came through, "token" for a personal access token, else "local" (the
// account's own password).
func SignInMethod(rc *httpx.RequestContext) string {
	switch {
	case rc == nil:
		return ""
	case rc.PAT:
		return "token"
	case rc.IdP != "":
		return rc.IdP
	}
	return "local"
}

// Repo provides persistence operations for User documents in the `users` collection.
type Repo struct {
	col    *pgdoc.Store
	issuer string // the customer realm's issuer; "" accepts any (tests, a site without one)
}

// NewRepo constructs a user repository backed by the `users` collection.
func NewRepo(db *pgdoc.DB) *Repo {
	return &Repo{col: db.C("users")}
}

// SetCustomerIssuer limits user rows to tokens of the customer realm. An operator's token, of
// another realm, then neither creates nor reaches a customer row: its address would be a second
// proven row for one person.
func (r *Repo) SetCustomerIssuer(issuer string) { r.issuer = issuer }

// ErrNotCustomer refuses a token of another realm than the customer one.
var ErrNotCustomer = httpx.Forbidden("This sign-in is not a customer account")

func (r *Repo) customer(issuer string) bool { return r.issuer == "" || issuer == r.issuer }

// EnsureIndexes creates the table + sub unique index + email index (app-enforced).
func (r *Repo) EnsureIndexes(ctx context.Context) error {
	if err := r.col.Ensure(ctx); err != nil {
		return err
	}
	if err := r.col.EnsureIndex(ctx, "sub_unique", true, pgdoc.F("sub")); err != nil {
		return err
	}
	return r.col.EnsureIndex(ctx, "email", false, pgdoc.F("email"))
}

func (r *Repo) FindByEmail(ctx context.Context, email string) (*User, error) {
	var u User
	found, err := r.col.FindOne(ctx, pgdoc.M{"email": email}, &u)
	if err != nil || !found {
		return nil, err
	}
	return &u, nil
}

// FindVerifiedByEmail returns the user whose email the IdP has verified, or nil.
// Matching a person by email (org add-member, project invites) must use this:
// anyone can sign up with an address they do not own.
func (r *Repo) FindVerifiedByEmail(ctx context.Context, email string) (*User, error) {
	var u User
	found, err := r.col.FindOne(ctx, pgdoc.M{"email": email, "emailConfirmedAt": pgdoc.M{"$ne": nil}}, &u)
	if err != nil || !found {
		return nil, err
	}
	return &u, nil
}

// EmailVerified reports whether the IdP has confirmed the user's current email.
func (u *User) EmailVerified() bool { return u.Email != "" && u.EmailConfirmedAt != nil }

func (r *Repo) FindBySub(ctx context.Context, sub string) (*User, error) {
	var u User
	found, err := r.col.FindOne(ctx, pgdoc.M{"sub": sub}, &u)
	if err != nil || !found {
		return nil, err
	}
	return &u, nil
}

// ExistsByID reports whether a user with the given id exists (used by the
// affiliate cfy check). An unknown/malformed id is "not found" (no error).
func (r *Repo) ExistsByID(ctx context.Context, id string) (bool, error) {
	return r.col.Exists(ctx, pgdoc.M{"_id": id})
}

// Require loads the User for the principal, GET-OR-CREATING it from the validated
// request-context claims on first sight (the auth-layer get-or-create). This makes the
// platform user exist by the time any authed client handler runs, independent of the FE's
// one-shot POST /user init (which races the dashboard's first queries and can leave a
// social-login user "not initialized"). Falls back to the 400 only when there are no
// usable claims in context (e.g. a non-request ctx in tests).
func (r *Repo) Require(ctx context.Context, sub string) (*User, error) {
	if rc := httpx.RC(ctx); rc != nil && rc.Sub == sub && !r.customer(rc.Issuer) {
		return nil, ErrNotCustomer
	}
	u, err := r.FindBySub(ctx, sub)
	if err != nil {
		return nil, httpx.AccessUnchecked(err)
	}
	if u != nil {
		return u, nil
	}
	// Absent → create from the already-validated access-token claims carried on the context.
	if rc := httpx.RC(ctx); rc != nil && rc.Sub != "" && rc.Sub == sub {
		return r.FromClaims(ctx, Claims{
			Sub: rc.Sub, Email: rc.Email, EmailVerified: rc.EmailVerified,
			GivenName: rc.GivenName, FamilyName: rc.FamilyName, Issuer: rc.Issuer, IdP: rc.IdP,
		})
	}
	return nil, httpx.BadRequest("User is not initialized")
}

// FromClaims resolves the principal to a User, creating it on first sight
// (get-or-create by sub) and refreshing name/identity. The returned User
// always exists in the datastore. Claims of another issuer than the customer realm's are refused.
func (r *Repo) FromClaims(ctx context.Context, c Claims) (*User, error) {
	if !r.customer(c.Issuer) {
		return nil, ErrNotCustomer
	}
	existing, err := r.FindBySub(ctx, c.Sub)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	bind := OrgAlias(c.IdP)
	if existing == nil {
		u := &User{
			Sub:          c.Sub,
			Email:        c.Email,
			FirstName:    c.GivenName,
			LastName:     c.FamilyName,
			ModelVersion: 1,
			Identities:   []Identity{{Sub: c.Sub, Issuer: c.Issuer}},
			SSOAlias:     bind,
			CreatedAt:    &now,
			UpdatedAt:    &now,
		}
		if c.Email != "" && c.EmailVerified {
			u.EmailConfirmedAt = &now
		}
		id, err := r.col.InsertOne(ctx, u)
		if err != nil {
			// Lost a concurrent first-sight race (sub_unique): another request
			// created the user between our find and insert — read theirs back.
			if again, ferr := r.FindBySub(ctx, c.Sub); ferr == nil && again != nil {
				return again, nil
			}
			return nil, err
		}
		u.ID = id
		return u, nil
	}
	// Refresh email/name from claims if changed; skip the write entirely when nothing
	// changed — FromClaims runs on every request and an unconditional updatedAt bump
	// would issue a users UPDATE per API call.
	set := pgdoc.M{}
	var unset []string
	if c.Email != "" {
		changed := c.Email != existing.Email
		if changed {
			set["email"] = c.Email
			existing.Email = c.Email
		}
		// emailConfirmedAt mirrors the claim for the CURRENT email: stamped when it
		// becomes verified (or changes while verified), cleared when it is not.
		switch {
		case c.EmailVerified && (changed || existing.EmailConfirmedAt == nil):
			set["emailConfirmedAt"] = now
			existing.EmailConfirmedAt = &now
		case !c.EmailVerified && existing.EmailConfirmedAt != nil:
			unset = append(unset, "emailConfirmedAt")
			existing.EmailConfirmedAt = nil
		}
	}
	if bind != "" && OrgAlias(existing.SSOAlias) == "" {
		set["ssoAlias"] = bind
		existing.SSOAlias = bind
	}
	if c.GivenName != "" && c.GivenName != existing.FirstName {
		set["firstName"] = c.GivenName
		existing.FirstName = c.GivenName
	}
	if c.FamilyName != "" && c.FamilyName != existing.LastName {
		set["lastName"] = c.FamilyName
		existing.LastName = c.FamilyName
	}
	if len(set) > 0 || len(unset) > 0 {
		set["updatedAt"] = now
		if _, err := r.col.SetFieldsOne(ctx, pgdoc.M{"sub": c.Sub}, set, unset); err != nil {
			return nil, err
		}
		existing.UpdatedAt = &now
	}
	return existing, nil
}

// ClearSSOAlias releases every user from an IdP that no longer exists.
func (r *Repo) ClearSSOAlias(ctx context.Context, alias string) error {
	_, err := r.col.SetFields(ctx, pgdoc.M{"ssoAlias": alias}, pgdoc.M{"updatedAt": time.Now().UTC()}, []string{"ssoAlias"})
	return err
}

// UpdateName applies firstName/lastName only when non-blank.
// Returns the updated user and whether anything changed.
func (r *Repo) UpdateName(ctx context.Context, sub, first, last string) (*User, bool, error) {
	u, err := r.FindBySub(ctx, sub)
	if err != nil || u == nil {
		return u, false, err
	}
	set := pgdoc.M{}
	if first != "" && first != u.FirstName {
		set["firstName"] = first
		u.FirstName = first
	}
	if last != "" && last != u.LastName {
		set["lastName"] = last
		u.LastName = last
	}
	if len(set) == 0 {
		return u, false, nil
	}
	now := time.Now().UTC()
	set["updatedAt"] = now
	if _, err := r.col.SetFieldsOne(ctx, pgdoc.M{"sub": sub}, set, nil); err != nil {
		return nil, false, err
	}
	u.UpdatedAt = &now
	return u, true, nil
}

// SetCustomInfo sets customInfo[key]=value (initializing the map) and returns
// the whole map (echoes the full customInfo).
func (r *Repo) SetCustomInfo(ctx context.Context, sub, key string, value any) (map[string]any, error) {
	u, err := r.FindBySub(ctx, sub)
	if err != nil || u == nil {
		return nil, err
	}
	if u.CustomInfo == nil {
		u.CustomInfo = map[string]any{}
	}
	u.CustomInfo[key] = value
	if err := r.replaceCustomInfo(ctx, sub, u.CustomInfo); err != nil {
		return nil, err
	}
	return u.CustomInfo, nil
}

// DeleteCustomInfo removes customInfo[key] and returns the whole map.
func (r *Repo) DeleteCustomInfo(ctx context.Context, sub, key string) (map[string]any, error) {
	u, err := r.FindBySub(ctx, sub)
	if err != nil || u == nil {
		return nil, err
	}
	if u.CustomInfo == nil {
		u.CustomInfo = map[string]any{}
	}
	delete(u.CustomInfo, key)
	if err := r.replaceCustomInfo(ctx, sub, u.CustomInfo); err != nil {
		return nil, err
	}
	return u.CustomInfo, nil
}

func (r *Repo) replaceCustomInfo(ctx context.Context, sub string, ci map[string]any) error {
	_, err := r.col.SetFieldsOne(ctx, pgdoc.M{"sub": sub},
		pgdoc.M{"customInfo": ci, "updatedAt": time.Now().UTC()}, nil)
	return err
}
