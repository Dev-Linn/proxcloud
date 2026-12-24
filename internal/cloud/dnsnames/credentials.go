package dnsnames

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"golang.org/x/net/idna"

	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
	"github.com/mutex-solutions/proxcloud/pkg/textcrypt"
)

// Site owns what belongs to the site itself and to no project. A real project id is 24 hexadecimal characters.
const Site = "site"

const (
	maxCredentials = 10              // per owner
	busyFor        = 2 * time.Minute // longer than checkLimit: a check that still runs is never taken for a dead one
	checkLimit     = time.Minute
	cleanTries     = 5
	// settleFor is how long an empty answer proves nothing: a write whose answer was lost may still show up. Counted from
	// the claim the value was stored in, so it is far longer than checkLimit, in which the write must start.
	settleFor = 5 * time.Minute
	// giveUpAfter is how long a test record that cannot be removed holds up the deletion of its project.
	giveUpAfter = 24 * time.Hour
	challenge   = "_acme-challenge."

	noKeyMsg       = "DNS tokens are not available: the portal has no encryption key to protect them with. Ask the operator to set an encryption key of 32 characters or more"
	unavailableMsg = "Cloudflare does not answer now. Nothing was changed here. Try again in a few minutes"
	unknownMsg     = "Cloudflare did not say whether it wrote the test record at %s. The portal looks for it for some minutes and removes it. Try again in a few minutes"
	refusedMsg     = "Cloudflare does not accept this token. It may be mistyped, expired or withdrawn, or limited to addresses that are not this portal's"
	rightsMsg      = "A token needs two rights at Cloudflare, for the domain it is for: Zone, DNS, Edit and Zone, Zone, Read"
	busyMsg        = "This token is being checked or changed right now. Try again in a moment"
)

var (
	credentialName = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,30}[a-z0-9])?$`)
	cfToken        = regexp.MustCompile(`^[A-Za-z0-9_-]{40,128}$`)
	// cfGlobalKey is the key of a whole Cloudflare account, in the form with a prefix and in the older one.
	cfGlobalKey = regexp.MustCompile(`^(cfk_.*|[0-9a-f]{37,45})$`)
)

// Zone is a domain a token can see. Editable says that a record was written there and removed again with this token, at
// the last check that got an answer to both; the list of a provider proves no right to write.
type Zone struct {
	Name     string `json:"name"`
	ZoneID   string `json:"zoneId"`
	Active   bool   `json:"active"` // the provider serves the domain; false while its name servers still are elsewhere
	Editable bool   `json:"editable"`
	// CheckedAt is when writing was last tried.
	CheckedAt *time.Time `json:"checkedAt,omitempty"`
}

// probe is a test record: stored before it is written, dropped once it is known to be gone.
type probe struct {
	ZoneID string    `json:"zoneId"`
	Name   string    `json:"name"`
	Value  string    `json:"value"`
	Tries  int       `json:"tries,omitempty"` // refusals to remove it; an outage is none
	At     time.Time `json:"at"`              // database time of the claim it was stored in
}

// Credential is a row of dnsCredential: a DNS token of a project, or of the site. No answer, log line or audit event
// holds the token: answers are made of View.
type Credential struct {
	ID        string     `json:"id"`
	ProjectID string     `json:"projectId"`
	Name      string     `json:"name"`
	Provider  string     `json:"provider"`
	KeyID     string     `json:"keyId"`  // the portal key the token is sealed with (public)
	Sealed    string     `json:"sealed"` // base64 of the sealed token
	Zones     []Zone     `json:"zones"`
	Problem   string     `json:"problem,omitempty"`
	CreatedAt *time.Time `json:"createdAt"`
	CreatedBy string     `json:"createdBy,omitempty"`
	CheckedAt *time.Time `json:"checkedAt,omitempty"`
	Probes    []probe    `json:"probes,omitempty"`
	// BusyUntil (database time) is set while a check, a change or a cleanup of this row runs. It ends by itself after a
	// crash. Claim names that run: one that outlived its time writes nothing over the next one's work (held).
	BusyUntil *time.Time `json:"busyUntil,omitempty"`
	Claim     string     `json:"claim,omitempty"`
	claimedAt time.Time  // database time
}

// Record is a TXT record the portal wrote, or may have written, and has not removed.
type Record struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// View is a credential as the API answers it.
type View struct {
	ID        string     `json:"id"`
	Name      string     `json:"name"`
	Provider  string     `json:"provider"`
	Zones     []Zone     `json:"zones"`
	Problem   string     `json:"problem,omitempty"` // why the provider refused the token at the last check
	CreatedAt *time.Time `json:"createdAt"`
	CheckedAt *time.Time `json:"checkedAt,omitempty"` // when the provider last listed the domains
	// Pending are test records the portal still tries to remove.
	Pending []Record `json:"pending,omitempty"`
	// Leftover are test records the portal gave up removing. The owner of the domain can delete them.
	Leftover []Record `json:"leftover,omitempty"`
}

// CheckResult is what a check found.
type CheckResult struct {
	OK      bool   `json:"ok"`
	Zone    string `json:"zone,omitempty"`
	Record  string `json:"record,omitempty"` // the name the test record was written at
	Message string `json:"message"`
}

func (c *Credential) view() View {
	v := View{ID: c.ID, Name: c.Name, Provider: c.Provider, Zones: c.Zones, Problem: c.Problem, CreatedAt: c.CreatedAt, CheckedAt: c.CheckedAt}
	if v.Zones == nil {
		v.Zones = []Zone{}
	}
	for _, p := range c.Probes {
		if p.Tries >= cleanTries {
			v.Leftover = append(v.Leftover, Record{Name: p.Name, Value: p.Value})
		} else {
			v.Pending = append(v.Pending, Record{Name: p.Name, Value: p.Value})
		}
	}
	return v
}

// records names every test record of the row.
func (c *Credential) records() []Record {
	out := make([]Record, len(c.Probes))
	for i, p := range c.Probes {
		out[i] = Record{Name: p.Name, Value: p.Value}
	}
	return out
}

// Field is one input of a provider's form.
type Field struct {
	Name   string `json:"name"`
	Label  string `json:"label"`
	Secret bool   `json:"secret"`
	Help   string `json:"help"`
}

// Provider is a DNS provider whose token the portal takes. None has a field for an address of its API: the portal would
// send requests wherever a customer points it.
type Provider struct {
	ID     string  `json:"id"`
	Name   string  `json:"name"`
	Fields []Field `json:"fields"`
}

// Providers are the providers a credential can name.
var Providers = []Provider{{ID: "cloudflare", Name: "Cloudflare", Fields: []Field{{
	Name: "token", Label: "API token", Secret: true,
	Help: rightsMsg + ". Make it for one domain alone. The Global API Key is not taken: it opens the whole account",
}}}}

// Credentials keeps the DNS tokens. Keys nil: no token is taken or used.
type Credentials struct {
	Store    *pgdoc.Store
	Keys     *textcrypt.BlobKeys
	Endpoint string // Cloudflare's API; tests set it
}

// NewCredentials keeps the rows in s, each token sealed with keys.
func NewCredentials(s *pgdoc.Store, keys *textcrypt.BlobKeys) *Credentials {
	return &Credentials{Store: s, Keys: keys, Endpoint: cloudflareAPI}
}

func conflict(msg string) error { return httpx.NewError(http.StatusConflict, http.StatusConflict, msg) }

func notFound() error { return httpx.NotFound("DNS token not found") }

func credentialAAD(owner, id string) []byte {
	return []byte("dns-credential\x00" + owner + "\x00" + id)
}

func (s *Credentials) seal(c *Credential, token string) error {
	noKey := httpx.NewError(http.StatusServiceUnavailable, http.StatusServiceUnavailable, noKeyMsg)
	if s.Keys == nil {
		return noKey
	}
	keyID, blob, err := s.Keys.Seal([]byte(token), credentialAAD(c.ProjectID, c.ID))
	if errors.Is(err, textcrypt.ErrBlobKey) {
		return noKey
	} else if err != nil {
		return errors.New("the DNS token could not be sealed")
	}
	c.KeyID, c.Sealed = keyID, base64.StdEncoding.EncodeToString(blob)
	return nil
}

// client opens the token of a row. It fails closed: a blob that is not this owner's and this id's does not open.
func (s *Credentials) client(c *Credential) (cloudflare, error) {
	unreadable := httpx.NewError(http.StatusServiceUnavailable, http.StatusServiceUnavailable, "This token cannot be read: the portal's encryption key is missing or is not the one it was stored with. Enter the token again")
	blob, err := base64.StdEncoding.DecodeString(c.Sealed)
	if err != nil || s.Keys == nil {
		return cloudflare{}, unreadable
	}
	token, err := s.Keys.Open(c.KeyID, blob, credentialAAD(c.ProjectID, c.ID))
	if err != nil {
		return cloudflare{}, unreadable
	}
	return cloudflare{endpoint: s.Endpoint, token: string(token)}, nil
}

// tokenZones checks a token that was just entered: its form, that the provider takes it, and that it sees a domain.
func (s *Credentials) tokenZones(ctx context.Context, token string) ([]Zone, error) {
	switch {
	case cfGlobalKey.MatchString(token):
		return nil, httpx.BadRequest("This is the Global API Key, which opens the whole Cloudflare account. Make an API token instead. " + rightsMsg)
	case !cfToken.MatchString(token):
		return nil, httpx.BadRequest("This is not a Cloudflare API token: one has at least 40 letters, digits, dashes and underscores, without spaces")
	}
	if s.Keys == nil { // before the token travels
		return nil, httpx.NewError(http.StatusServiceUnavailable, http.StatusServiceUnavailable, noKeyMsg)
	}
	zones, err := listZones(ctx, cloudflare{endpoint: s.Endpoint, token: token}, nil)
	if err != nil {
		return nil, listErr(err)
	}
	if len(zones) == 0 {
		return nil, httpx.BadRequest("This token sees no domain. " + rightsMsg)
	}
	return zones, nil
}

// listErr words a failure of listZones for the user, with what the provider said as the cause.
func listErr(err error) error {
	var no *refusal
	switch {
	case errors.As(err, &no):
		return httpx.BadRequest(refusedMsg + ". " + rightsMsg).WithCause(err)
	case errors.Is(err, errTooManyZones):
		return httpx.BadRequest("This token sees more than 2000 domains. Make one for the domain you need")
	}
	return httpx.NewError(http.StatusBadGateway, http.StatusBadGateway, unavailableMsg).WithCause(err)
}

// listZones reads the domains the token sees; what was proved about a domain in known is kept.
func listZones(ctx context.Context, cf cloudflare, known []Zone) ([]Zone, error) {
	list, err := cf.zones(ctx)
	if err != nil {
		return nil, err
	}
	zones := make([]Zone, len(list))
	for i, z := range list {
		zones[i] = Zone{Name: strings.ToLower(z.Name), ZoneID: z.ID, Active: z.Status == "active"}
		if at := slices.IndexFunc(known, func(k Zone) bool { return k.ZoneID == z.ID }); at >= 0 {
			zones[i].Editable, zones[i].CheckedAt = known[at].Editable, known[at].CheckedAt
		}
	}
	return zones, nil
}

// List is the owner's credentials, newest first.
func (s *Credentials) List(ctx context.Context, owner string) ([]View, error) {
	var rows []Credential
	if err := s.Store.Find(ctx, pgdoc.M{"projectId": owner}, &rows, pgdoc.Sort(pgdoc.DescK("createdAt", pgdoc.KTime))); err != nil {
		return nil, err
	}
	out := make([]View, len(rows))
	for i := range rows {
		out[i] = rows[i].view()
	}
	return out, nil
}

func checkName(name string) error {
	if !credentialName.MatchString(name) {
		return httpx.BadRequest("Names of DNS tokens use lowercase letters, digits and dashes, at most 32 characters")
	}
	return nil
}

// Create checks a token at its provider and stores it. allowed runs in the transaction that stores the row: the
// provider's answer took a while, and the project may have been suspended or deleted meanwhile.
func (s *Credentials) Create(ctx context.Context, owner, sub, name, provider, token string, allowed func(context.Context) error) (*Credential, error) {
	if err := checkName(name); err != nil {
		return nil, err
	}
	if !slices.ContainsFunc(Providers, func(p Provider) bool { return p.ID == provider }) {
		return nil, httpx.BadRequest("Unknown DNS provider. This portal takes tokens of: cloudflare")
	}
	asked, cancel := context.WithTimeout(ctx, checkLimit)
	defer cancel()
	zones, err := s.tokenZones(asked, token)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	c := &Credential{ID: pgdoc.NewID(), ProjectID: owner, Name: name, Provider: provider, Zones: zones, CreatedAt: &now, CreatedBy: sub, CheckedAt: &now}
	if err := s.seal(c, token); err != nil {
		return nil, err
	}
	return c, s.Store.DB().WithTx(ctx, func(tc context.Context) error {
		if err := s.nameFree(tc, c); err != nil {
			return err
		}
		if n, err := s.Store.Count(tc, pgdoc.M{"projectId": owner}); err != nil {
			return err
		} else if n >= maxCredentials {
			return conflict(fmt.Sprintf("At most %d DNS tokens can be kept here. Delete one that is not used", maxCredentials))
		}
		if err := allowed(tc); err != nil {
			return err
		}
		_, err := s.Store.InsertOne(tc, c)
		return err
	})
}

// nameFree takes the owner's lock until the transaction ends and refuses a name another row of the owner has.
func (s *Credentials) nameFree(tc context.Context, c *Credential) error {
	if err := s.Store.DB().LockXact(tc, "dns-credentials:"+c.ProjectID); err != nil {
		return err
	}
	taken, err := s.Store.Exists(tc, pgdoc.M{"projectId": c.ProjectID, "name": c.Name, "_id": pgdoc.M{"$ne": c.ID}})
	if err == nil && taken {
		err = conflict("There is already a DNS token named " + c.Name)
	}
	return err
}

// claim marks the row busy and returns it: one check, change or cleanup at a time, across replicas. No lock and no
// database connection is held while the provider is asked. The time is the database's: the replicas' clocks may differ.
func (s *Credentials) claim(ctx context.Context, owner, id string) (*Credential, error) {
	var c Credential
	err := s.Store.DB().WithTx(ctx, func(tc context.Context) error {
		found, err := s.Store.GetForUpdate(tc, id, &c)
		if err != nil {
			return err
		}
		if !found || c.ProjectID != owner {
			return notFound()
		}
		tx, err := s.Store.DB().Tx(tc)
		if err != nil {
			return err
		}
		if err := tx.QueryRow(tc, "SELECT clock_timestamp()").Scan(&c.claimedAt); err != nil {
			return err
		}
		if c.BusyUntil != nil && c.claimedAt.Before(*c.BusyUntil) {
			return conflict(busyMsg)
		}
		until := c.claimedAt.UTC().Add(busyFor)
		c.BusyUntil, c.Claim = &until, pgdoc.NewID()
		_, err = s.Store.Replace(tc, id, &c)
		return err
	})
	if err != nil {
		return nil, err
	}
	return &c, nil
}

// held runs write in a transaction that locks the row, and only while the claim is still this one's: a run that was
// stopped for longer than busyFor finds the row changed, claimed by another or gone, and must leave it alone.
func (s *Credentials) held(ctx context.Context, c *Credential, write func(tc context.Context) error) error {
	return s.Store.DB().WithTx(ctx, func(tc context.Context) error {
		var row Credential
		found, err := s.Store.GetForUpdate(tc, c.ID, &row)
		switch {
		case err != nil:
			return err
		case !found:
			return notFound()
		case row.Claim != c.Claim:
			return conflict(busyMsg)
		}
		return write(tc)
	})
}

// release writes the claimed row back and ends the claim, in the transaction of held.
func (s *Credentials) release(tc context.Context, c *Credential) error {
	done := *c
	done.BusyUntil, done.Claim = nil, ""
	_, err := s.Store.Replace(tc, c.ID, &done)
	return err
}

// save writes the claimed row back and ends the claim. The caller may be gone by then, so its context does not count.
func (s *Credentials) save(ctx context.Context, c *Credential) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	return s.held(ctx, c, func(tc context.Context) error { return s.release(tc, c) })
}

// giveBack ends the claim of a row whose change failed. When that fails too, the claim ends by itself.
func (s *Credentials) giveBack(ctx context.Context, c *Credential) {
	if err := s.save(ctx, c); err != nil {
		slog.Warn("DNS token: the claim of a failed change was not given back", "credential", c.ID, "err", err)
	}
}

// Update renames a credential, replaces its token, or both; an empty text leaves that as it is. With a new token
// nothing is proved any more.
func (s *Credentials) Update(ctx context.Context, owner, id, name, token string, allowed func(context.Context) error) (*Credential, error) {
	if name == "" && token == "" {
		return nil, httpx.BadRequest("Send a new name, a new token or both")
	}
	if name != "" {
		if err := checkName(name); err != nil {
			return nil, err
		}
	}
	ctx, cancel := context.WithTimeout(ctx, checkLimit)
	defer cancel()
	old, err := s.claim(ctx, owner, id)
	if err != nil {
		return nil, err
	}
	c := *old
	if name != "" {
		c.Name = name
	}
	if token != "" {
		now := time.Now().UTC()
		c.CheckedAt, c.Problem = &now, ""
		if c.Zones, err = s.tokenZones(ctx, token); err == nil {
			s.clean(ctx, old, true) // the new token may not reach what the old one wrote
			c.Probes = slices.Clone(old.Probes)
			for i := range c.Probes {
				c.Probes[i].Tries = 0 // what the old token was refused, the new one may do
			}
			err = s.seal(&c, token)
		}
	}
	if err == nil {
		err = s.held(ctx, old, func(tc context.Context) error {
			if err := s.nameFree(tc, &c); err != nil {
				return err
			}
			if err := allowed(tc); err != nil {
				return err
			}
			return s.release(tc, &c)
		})
	}
	if err != nil {
		s.giveBack(ctx, old)
		return nil, err
	}
	return &c, nil
}

// Delete removes a credential, and first what a check left at the provider. A token the provider refuses does not keep
// its row: the answer then names the records that stay.
func (s *Credentials) Delete(ctx context.Context, owner, id string) (*Credential, []Record, error) {
	ctx, cancel := context.WithTimeout(ctx, checkLimit)
	defer cancel()
	c, err := s.claim(ctx, owner, id)
	if err != nil {
		return nil, nil, err
	}
	s.clean(ctx, c, true)
	if err := s.remove(ctx, c); err != nil {
		return nil, nil, err
	}
	return c, c.records(), nil
}

// remove deletes the claimed row, or gives it back.
func (s *Credentials) remove(ctx context.Context, c *Credential) error {
	err := s.held(ctx, c, func(tc context.Context) error {
		_, err := s.Store.DeleteByID(tc, c.ID)
		return err
	})
	if err != nil {
		s.giveBack(ctx, c)
	}
	return err
}

// DeleteOwner removes every credential of a project that is being deleted. An error asks for another pass: a check still
// runs, the database failed, or a test record is not removed yet. Records that five refusals or a day of trying did not
// remove no longer hold up the deletion; they are logged, since the list that would name them goes with the project.
func (s *Credentials) DeleteOwner(ctx context.Context, owner string) error {
	var rows []Credential
	// The lock waits for a Create that was allowed before the deletion began; a later one is refused.
	if err := s.Store.DB().WithTx(ctx, func(tc context.Context) error {
		if err := s.Store.DB().LockXact(tc, "dns-credentials:"+owner); err != nil {
			return err
		}
		return s.Store.Find(tc, pgdoc.M{"projectId": owner}, &rows)
	}); err != nil {
		return err
	}
	var errs []error
	for _, r := range rows {
		if err := s.deleteOrRetry(ctx, owner, r.ID); err != nil {
			errs = append(errs, fmt.Errorf("DNS token %s: %w", r.ID, err))
		}
	}
	return errors.Join(errs...)
}

func (s *Credentials) deleteOrRetry(ctx context.Context, owner, id string) error {
	ctx, cancel := context.WithTimeout(ctx, checkLimit)
	defer cancel()
	c, err := s.claim(ctx, owner, id)
	if err != nil {
		return err
	}
	s.clean(ctx, c, true)
	if slices.ContainsFunc(c.Probes, func(p probe) bool { return p.Tries < cleanTries && c.claimedAt.Sub(p.At) < giveUpAfter }) {
		if err := s.save(ctx, c); err != nil {
			return err
		}
		return errors.New("a test record at the provider is not removed yet")
	}
	if err := s.remove(ctx, c); err != nil {
		return err
	}
	for _, r := range c.records() {
		slog.Warn("DNS token: deleted with its project, a test record may be left at the provider; the owner of the domain can delete it",
			"project", owner, "credential", id, "record", r.Name, "value", r.Value)
	}
	return nil
}

// challengeName is the record an authority asks for to prove name, which may be a wildcard.
func challengeName(name string) (bare, record string, err error) {
	bare = strings.TrimPrefix(strings.TrimSuffix(strings.TrimSpace(name), "."), "*.")
	bare, err = idna.Lookup.ToASCII(bare)
	bare = strings.ToLower(bare)
	if err != nil || !strings.Contains(bare, ".") || len(challenge+bare) > 253 {
		return "", "", httpx.BadRequest("Enter a domain name, such as shop.example.org or *.example.org")
	}
	return bare, challenge + bare, nil
}

// zoneOf is the longest domain of the list that holds name, and of two with the same name the one the provider serves.
func zoneOf(zones []Zone, name string) *Zone {
	var best *Zone
	for i := range zones {
		z := &zones[i]
		if name != z.Name && !strings.HasSuffix(name, "."+z.Name) {
			continue
		}
		if best == nil || len(z.Name) > len(best.Name) || len(z.Name) == len(best.Name) && z.Active && !best.Active {
			best = z
		}
	}
	return best
}

// Check reads again which domains the token sees. With a name it also proves the right a certificate for that name
// needs: it writes a random TXT value at the name's challenge record and removes it. What stands there stays.
//
// The value is stored before it is written, so that a crash in between leaves nothing unknown in the domain: Sweep
// removes it. A check that began is finished also when the caller hangs up.
func (s *Credentials) Check(ctx context.Context, owner, id, name string) (*Credential, *CheckResult, error) {
	var bare, record string
	if name != "" {
		var err error
		if bare, record, err = challengeName(name); err != nil {
			return nil, nil, err
		}
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), checkLimit)
	defer cancel()
	c, err := s.claim(ctx, owner, id)
	if err != nil {
		return nil, nil, err
	}
	res, err := s.check(ctx, c, bare, record)
	if serr := s.save(ctx, c); err == nil {
		err = serr
	}
	if err != nil {
		return nil, nil, err
	}
	return c, res, nil
}

func (s *Credentials) check(ctx context.Context, c *Credential, bare, record string) (*CheckResult, error) {
	cf, err := s.client(c)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	zones, err := listZones(ctx, cf, c.Zones)
	if no := (*refusal)(nil); errors.As(err, &no) {
		c.Problem, c.CheckedAt = refusedMsg, &now
		for i := range c.Zones {
			c.Zones[i].Editable = false
		}
		return &CheckResult{Message: refusedMsg}, nil
	} else if err != nil {
		return nil, listErr(err)
	}
	c.Zones, c.CheckedAt, c.Problem = zones, &now, ""
	s.clean(ctx, c, true)
	if record == "" {
		return &CheckResult{OK: true, Message: "Cloudflare accepts this token. Whether it may write is proved for one name at a time"}, nil
	}
	z := zoneOf(c.Zones, bare)
	if z == nil {
		return &CheckResult{Message: "This token does not see a domain that holds " + bare}, nil
	}
	res := &CheckResult{Zone: z.Name, Record: record}
	raw := make([]byte, 24)
	if _, err := rand.Read(raw); err != nil {
		return nil, err
	}
	p := probe{ZoneID: z.ZoneID, Name: record, Value: "proxcloud-check-" + base64.RawURLEncoding.EncodeToString(raw), At: c.claimedAt.UTC()}
	c.Probes = append(c.Probes, p)
	if err := s.held(ctx, c, func(tc context.Context) error { // the row stays claimed
		_, err := s.Store.Replace(tc, c.ID, c)
		return err
	}); err != nil {
		return nil, err // also when it was deleted, or claimed by another since: nothing is written then
	}
	recID, err := cf.addTXT(ctx, p.ZoneID, p.Name, p.Value)
	var no *refusal
	if errors.As(err, &no) {
		c.Probes = c.Probes[:len(c.Probes)-1] // a clear no: nothing was written
		z.Editable, z.CheckedAt = false, &now
		if res.Message = "Cloudflare did not take a record at " + record + ". A CNAME or NS record at that name can be the reason"; no.token() {
			res.Message = "This token may not change records of " + z.Name + ". " + rightsMsg
		}
		return res, nil
	} else if err != nil { // written or not: the probe stays until that is known
		return nil, httpx.NewError(http.StatusBadGateway, http.StatusBadGateway, fmt.Sprintf(unknownMsg, record)).WithCause(err)
	}
	if err := cf.deleteRecord(ctx, p.ZoneID, recID); err != nil { // proved is writing and removing; an outage disproves nothing
		if errors.As(err, &no) {
			z.Editable, z.CheckedAt = false, &now
		}
		slog.Warn("DNS token check: the test record is not removed yet", "credential", c.ID, "record", p.Name, "err", err)
		res.Message = "The test record at " + record + " was written, but it is not removed yet. The portal tries that again. Check again in a few minutes"
		return res, nil
	}
	c.Probes = c.Probes[:len(c.Probes)-1]
	z.Editable, z.CheckedAt = true, &now
	res.OK, res.Message = true, "This token may change the records of "+z.Name
	if !z.Active {
		res.Message += ", but Cloudflare does not serve that domain yet: its name servers are elsewhere"
	}
	return res, nil
}

// clean removes the test records a check left. Only a clear refusal of the provider counts as a try: an outage passes, and
// so does a missing portal key. all: also those that were given up, since somebody asked.
func (s *Credentials) clean(ctx context.Context, c *Credential, all bool) {
	if len(c.Probes) == 0 {
		return
	}
	cf, err := s.client(c)
	if err != nil {
		slog.Warn("DNS token: test records wait, the token cannot be read", "credential", c.ID, "records", len(c.Probes))
		return
	}
	ctx, cancel := context.WithTimeout(ctx, checkLimit/2)
	defer cancel()
	var left []probe
	for _, p := range c.Probes {
		if all || p.Tries < cleanTries {
			found, err := cf.removeTXT(ctx, p.ZoneID, p.Name, p.Value)
			if err == nil && (found || c.claimedAt.Sub(p.At) >= settleFor) {
				continue
			}
			if no := (*refusal)(nil); errors.As(err, &no) {
				p.Tries++
			}
			if err != nil {
				slog.Warn("DNS token: a test record could not be removed", "credential", c.ID, "record", p.Name, "tries", p.Tries, "err", err)
			}
		}
		left = append(left, p)
	}
	c.Probes = left
}

// Sweep removes the test records of checks that did not get to it: a crash, or a provider that did not answer. After
// cleanTries refusals a record is left to its owner, who sees it in the list (View.Leftover).
func (s *Credentials) Sweep(ctx context.Context) {
	var rows []Credential
	if err := s.Store.Find(ctx, pgdoc.M{"probes": pgdoc.M{"$exists": true}}, &rows); err != nil {
		slog.Error("DNS tokens: cleanup", "err", err)
		return
	}
	for _, r := range rows {
		if !slices.ContainsFunc(r.Probes, func(p probe) bool { return p.Tries < cleanTries }) {
			continue
		}
		c, err := s.claim(ctx, r.ProjectID, r.ID)
		if err != nil {
			continue // a check of it runs, or it is gone
		}
		s.clean(ctx, c, false)
		if err := s.save(ctx, c); err != nil {
			slog.Error("DNS tokens: cleanup", "credential", c.ID, "err", err)
		}
	}
}
