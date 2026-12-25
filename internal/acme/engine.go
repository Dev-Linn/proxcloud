// Package acme gets certificates from an ACME authority such as Let's Encrypt, with DNS-01 challenges.
//
// A certificate is asked for with Start. Each try is one row of certificateOrder and one durable job
// (durablejobs.CertificateIssue, key = the row's id), and makes one call of the ACME library. What a try does outside is
// stored before it is done: that it started, each TXT value, and the moment before the order is finalized, the only step
// after which the authority makes a certificate. The new private key is in memory only until the certificate is there.
//
// A run that finds what a stopped run left ends that try, removes its TXT values and queues the next one. Stopped before
// FinalizingAt, a try has cost nothing. Stopped after it, the authority may have made one certificate that nobody has the
// key of: it counts against the authority's limits (limits.go), so there are never more certificates than the rows count.
//
// Rows are the receipts of those limits, which hold for all projects together: they stay when a certificate or its project
// is deleted (Cancel ends what is open), and Sweep removes them when nothing asks for them any more.
//
// The engine has no DNS client (TXT), does not know where certificates are kept (Publish), and nobody calls it yet.
package acme

import (
	"cmp"
	"context"
	"crypto/x509"
	"errors"
	"log/slog"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/net/idna"
	"golang.org/x/net/publicsuffix"

	"github.com/mutex-solutions/proxcloud/internal/durablejobs"
	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
	"github.com/mutex-solutions/proxcloud/pkg/textcrypt"
)

const (
	orderTable   = "certificateOrder"
	accountTable = "acmeAccount"
	maxNames     = 20
	challenge    = "_acme-challenge."
)

// The kinds of key a certificate can have.
const (
	KeyECDSA = "ecdsa-p256" // the default
	KeyRSA   = "rsa-2048"   // for old mail and VPN clients
)

// How a try ended.
const (
	Issued     = "ISSUED"     // its certificate was published
	Failed     = "FAILED"     // the next try waits, longer each time
	Stopped    = "STOPPED"    // the process stopped, or the try had to begin again: the next one starts at once
	Limited    = "LIMITED"    // the authority asked to wait
	Cancelled  = "CANCELLED"  // nobody wants it any more
	Superseded = "SUPERSEDED" // the certificate got other content meanwhile
)

// ErrSuperseded is what Publish answers when the certificate no longer is at the order's BaseGeneration.
var ErrSuperseded = errors.New("the certificate has newer content")

// Authority is where certificates come from.
type Authority struct {
	ID        string // stored in the rows
	Directory string
	Roots     *x509.CertPool // whom to trust as the directory's server; nil: the system's authorities
	Public    bool           // its certificates must chain to an authority the system trusts
}

// LetsEncrypt is the authority for everybody.
var LetsEncrypt = Authority{ID: "letsencrypt", Directory: "https://acme-v02.api.letsencrypt.org/directory", Public: true}

// TXTWriter writes the proof into the DNS. A name may hold several values, of others too: each call is about one of them.
// Both calls may come again with the same value. Removing a value that is not there is no error. Neither sends anything any
// more once ctx has ended; what was sent before may still take effect for a moment (landsFor, removesFor).
type TXTWriter interface {
	AddTXT(ctx context.Context, projectID, owner, fqdn, value string) error
	RemoveTXT(ctx context.Context, projectID, owner, fqdn, value string) error
}

// Engine runs the orders.
type Engine struct {
	DB          *pgdoc.DB
	Jobs        *durablejobs.Store
	Keys        *textcrypt.BlobKeys // seals the account keys
	Authorities []Authority
	Resolvers   []string // powerdns.OwnershipResolvers; none: nothing is looked up, the authority is the first to look
	TXT         TXTWriter
	// Publish stores the certificate as the next generation of o.CertificateID, on tc and only while it still is at
	// o.BaseGeneration (else ErrSuperseded). key is in the clear.
	Publish func(tc context.Context, o *Order, chainPEM, keyPEM string) error
	// Site is read at every decision, since the operator can change it.
	Site    func(ctx context.Context) (Site, error)
	Workers int
	Poll    time.Duration
	Lease   time.Duration

	publicRoots *x509.CertPool // the tests' stand-in for the system's authorities
}

// Ask is a certificate somebody wants.
type Ask struct {
	CertificateID string
	Owner         string // project id, or dnsnames.Site
	Authority     string
	Names         []string
	KeyType       string
	// BaseGeneration is the generation the certificate has now; the new one is the next.
	BaseGeneration int64
	// WindowEnd is the end of the window in which the authority asks for the renewal (RFC 9773), when that is open now.
	// Only an order that starts in it is free of the authority's limits.
	WindowEnd time.Time
}

// Order is a row of certificateOrder: one try. All times are the database's.
type Order struct {
	ID             string   `json:"id"`
	CertificateID  string   `json:"certificateId"`
	Owner          string   `json:"projectId"`
	Authority      string   `json:"authority"`
	Names          []string `json:"names"`   // sorted
	Domains        []string `json:"domains"` // the registered domains of Names, sorted: the authority counts by these
	KeyType        string   `json:"keyType"`
	BaseGeneration int64    `json:"baseGeneration"`
	// Replaces is the row whose certificate this one renews, "" for a first one or after an upload.
	Replaces string `json:"replaces,omitempty"`
	// Exempt: the authority does not count this certificate. Only the first try to renew a generation is taken for it.
	// It holds until WindowEnd, and is looked at again when the order starts: that may be long after it was asked for.
	Exempt    bool       `json:"exempt,omitempty"`
	WindowEnd *time.Time `json:"windowEnd,omitempty"`
	Try       int        `json:"try"` // 1 for the one that was asked for
	Failures  int        `json:"failures,omitempty"`
	CreatedAt time.Time  `json:"createdAt"`
	// Reason and Message say why the order waits or how it failed; the next try carries them on. Message is a fixed
	// sentence, never the authority's text. Records are the DNS lines the customer has to add.
	Reason       string     `json:"reason,omitempty"`
	FullDomain   string     `json:"fullDomain,omitempty"` // of Domains, the one whose limit it waits for
	Message      string     `json:"message,omitempty"`
	Records      []string   `json:"records,omitempty"`
	NextTryAt    *time.Time `json:"nextTryAt,omitempty"` // an estimate where Reason is a limit
	StartedAt    *time.Time `json:"startedAt,omitempty"`
	TXT          []TXTValue `json:"txt,omitempty"` // written or about to be, and not known to be gone
	FinalizingAt *time.Time `json:"finalizingAt,omitempty"`
	EndedAt      *time.Time `json:"endedAt,omitempty"`
	Result       string     `json:"result,omitempty"` // "" while the order is open
	// Chain is the public part of the certificate. It is kept for its renewal and for a revocation until 30 days after its
	// end: both need the certificate itself, also when newer content has replaced it.
	Chain    string     `json:"chain,omitempty"`
	NotAfter *time.Time `json:"notAfter,omitempty"`
}

// TXTValue is one value the portal put at a challenge name.
type TXTValue struct {
	FQDN  string `json:"fqdn"`
	Value string `json:"value"`
	Tries int    `json:"tries,omitempty"` // failed tries to remove it; after cleanTries it is left to its owner
	// LandsUntil is when a write that was cut off can no longer take effect. Until then the value is not known to be gone,
	// also when it was removed.
	LandsUntil time.Time `json:"landsUntil"`
	// RemovingUntil is when a removal that was started can no longer take effect. Until then nobody writes the same value.
	RemovingUntil time.Time `json:"removingUntil,omitzero"`
}

func (v TXTValue) same(w TXTValue) bool { return v.FQDN == w.FQDN && v.Value == w.Value }

func (e *Engine) orders() *pgdoc.Store { return e.DB.C(orderTable) }

// Ensure makes the tables. It runs before the first Start.
func (e *Engine) Ensure(ctx context.Context) error {
	if err := e.orders().Ensure(ctx); err != nil {
		return err
	}
	if err := e.DB.C(accountTable).Ensure(ctx); err != nil {
		return err
	}
	return e.orders().EnsureIndex(ctx, "certificate", false, pgdoc.F("certificateId"))
}

func (e *Engine) authority(id string) (*Authority, bool) {
	i := slices.IndexFunc(e.Authorities, func(a Authority) bool { return a.ID == id })
	if i < 0 {
		return nil, false
	}
	return &e.Authorities[i], true
}

// lock serializes what is decided about one certificate, until tc's transaction ends.
func (e *Engine) lock(tc context.Context, certificateID string) error {
	return e.DB.LockXact(tc, "acme-certificate:"+certificateID)
}

// clock is the database's time: the replicas' clocks may differ.
func (e *Engine) clock(ctx context.Context) (now time.Time, err error) {
	const q = "SELECT clock_timestamp()"
	if tx, terr := e.DB.Tx(ctx); terr == nil {
		err = tx.QueryRow(ctx, q).Scan(&now)
	} else {
		err = e.DB.Pool.QueryRow(ctx, q).Scan(&now)
	}
	return now.UTC(), err
}

// Start asks for a certificate and answers its open order. An open order for the same is kept as it is, one for something
// else is cancelled. Start joins the caller's transaction; call it before the transaction locks the certificate's own row,
// which Publish locks later than this.
func (e *Engine) Start(ctx context.Context, ask Ask) (*Order, error) {
	names, domains, err := cleanNames(ask.Names)
	if err != nil {
		return nil, err
	}
	if _, ok := e.authority(ask.Authority); !ok {
		return nil, httpx.BadRequest("Unknown certificate authority")
	}
	keyType := cmp.Or(ask.KeyType, KeyECDSA)
	if keyType != KeyECDSA && keyType != KeyRSA {
		return nil, httpx.BadRequest("Keys are " + KeyECDSA + " or " + KeyRSA)
	}
	if ask.CertificateID == "" || ask.Owner == "" {
		return nil, errors.New("acme: an order needs a certificate and an owner")
	}
	o := &Order{ID: pgdoc.NewID(), CertificateID: ask.CertificateID, Owner: ask.Owner, Authority: ask.Authority, Names: names,
		Domains: domains, KeyType: keyType, BaseGeneration: ask.BaseGeneration, Try: 1}
	err = e.DB.WithTx(ctx, func(tc context.Context) error {
		if err := e.lock(tc, o.CertificateID); err != nil {
			return err
		}
		var open Order
		found, err := e.orders().FindOne(tc, openOrder(o.CertificateID), &open)
		if err != nil {
			return err
		}
		if found && open.Owner == o.Owner && open.Authority == o.Authority && open.KeyType == o.KeyType &&
			open.BaseGeneration == o.BaseGeneration && slices.Equal(open.Names, o.Names) {
			o = &open
			return nil
		}
		if err := e.Cancel(tc, o.CertificateID); err != nil {
			return err
		}
		if o.CreatedAt, err = e.clock(tc); err != nil {
			return err
		}
		// The row that made the generation the certificate has now. An ended certificate is not renewed but made new.
		var old Order
		found, err = e.orders().FindOne(tc, pgdoc.M{"certificateId": o.CertificateID, "authority": o.Authority, "projectId": o.Owner,
			"baseGeneration": o.BaseGeneration - 1, "result": Issued}, &old, pgdoc.Sort(pgdoc.DescK("createdAt", pgdoc.KTime)))
		if err != nil {
			return err
		}
		if found && old.NotAfter != nil && o.CreatedAt.Before(*old.NotAfter) {
			o.Replaces = old.ID
			tried, err := e.orders().Exists(tc, pgdoc.M{"certificateId": o.CertificateID, "baseGeneration": o.BaseGeneration,
				"startedAt": pgdoc.M{"$exists": true}})
			if err != nil {
				return err
			}
			if ask.WindowEnd.After(o.CreatedAt) && !tried {
				o.Exempt, o.WindowEnd = true, &ask.WindowEnd
			}
		}
		return e.insert(tc, o)
	})
	if err != nil {
		return nil, err
	}
	return o, nil
}

func openOrder(certificateID string) pgdoc.M {
	return pgdoc.M{"certificateId": certificateID, "result": pgdoc.M{"$exists": false}}
}

func (e *Engine) insert(tc context.Context, o *Order) error {
	if _, err := e.orders().InsertOne(tc, o); err != nil {
		return err
	}
	// The attempts are runs that stopped. Waiting takes none, and Sweep starts over with a job that used them all.
	_, err := e.Jobs.EnqueueTx(tc, durablejobs.CertificateIssue, o.ID, []byte(`{}`), 20)
	return err
}

// Cancel ends the open order of a certificate. A run that is at it finalizes and publishes nothing from now on, and its job
// removes what it wrote. Cancel joins the caller's transaction, as Start does.
func (e *Engine) Cancel(ctx context.Context, certificateID string) error {
	return e.DB.WithTx(ctx, func(tc context.Context) error {
		if err := e.lock(tc, certificateID); err != nil {
			return err
		}
		now, err := e.clock(tc)
		if err != nil {
			return err
		}
		_, err = e.orders().SetFields(tc, openOrder(certificateID), pgdoc.M{"result": Cancelled, "endedAt": now}, nil)
		return err
	})
}

// cleanNames checks the names of a certificate and answers them in the form of the row, with their registered domains.
func cleanNames(in []string) (names, domains []string, err error) {
	for _, raw := range in {
		name := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(raw), "."))
		bare, wildcard := strings.CutPrefix(name, "*.")
		bare, err := idna.Lookup.ToASCII(bare)
		_, ip := netip.ParseAddr(bare)
		if err != nil || ip == nil || !strings.Contains(bare, ".") || len(challenge+bare) > 253 {
			return nil, nil, httpx.BadRequest("Enter domain names, such as shop.example.org or *.example.org")
		}
		domain, err := publicsuffix.EffectiveTLDPlusOne(bare)
		if err != nil {
			return nil, nil, httpx.BadRequest(bare + " is not a domain of one owner: names of many owners are registered below it")
		}
		if name = bare; wildcard {
			name = "*." + bare
		}
		names, domains = append(names, name), append(domains, domain)
	}
	slices.Sort(names)
	slices.Sort(domains)
	names, domains = slices.Compact(names), slices.Compact(domains)
	if len(names) == 0 || len(names) > maxNames {
		return nil, nil, httpx.BadRequest("A certificate is for 1 to 20 names")
	}
	for _, name := range names { // Let's Encrypt refuses both in one certificate
		if _, parent, _ := strings.Cut(name, "."); name[0] != '*' && slices.Contains(names, "*."+parent) {
			return nil, nil, httpx.BadRequest("*." + parent + " covers " + name + " already. Leave one of the two out")
		}
	}
	return names, domains, nil
}

// Run works on the orders until ctx ends. A try that has not finalized is cancelled then and starts again in another
// process; one that has is finished first.
func (e *Engine) Run(ctx context.Context) {
	var workers sync.WaitGroup
	pause := func(d time.Duration) {
		t := time.NewTimer(d)
		defer t.Stop()
		select {
		case <-ctx.Done():
		case <-t.C:
		}
	}
	workers.Go(func() {
		for pause(e.Lease); ctx.Err() == nil; pause(e.Lease) {
			if err := e.Sweep(ctx); err != nil && ctx.Err() == nil {
				slog.Warn("certificate orders: sweep", "err", err)
			}
		}
	})
	for range e.Workers {
		workers.Go(func() {
			for ctx.Err() == nil {
				did, err := e.RunOnce(ctx)
				if err != nil && ctx.Err() == nil {
					slog.Warn("certificate order", "err", err)
				}
				if !did {
					pause(e.Poll)
				}
			}
		})
	}
	workers.Wait()
}

// RunOnce takes at most one order that is due; did reports whether there was one.
func (e *Engine) RunOnce(ctx context.Context) (did bool, err error) {
	j, err := e.Jobs.ClaimKinds(ctx, e.Lease, []string{durablejobs.CertificateIssue})
	if err != nil || j == nil {
		return false, err
	}
	renew := func(ctx context.Context) error { return e.Jobs.Renew(ctx, j, e.Lease) }
	return true, durablejobs.WithLease(ctx, e.Lease, renew, func(work context.Context) error { return e.run(work, j) })
}

// Sweep starts over with orders whose job is dead (its runs stopped too often), since nothing else would ever look at them
// again, and removes the rows nobody needs: 30 days after the end of the try and of its certificate.
func (e *Engine) Sweep(ctx context.Context) error {
	rows, err := e.DB.Pool.Query(ctx, `SELECT j.id::text FROM durable_job j JOIN "`+orderTable+`" o ON o.id=j.key WHERE j.kind=$1 AND j.state='dead' LIMIT 100`,
		durablejobs.CertificateIssue)
	if err != nil {
		return err
	}
	dead, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, id := range dead {
		err := e.Jobs.Replay(ctx, id, "certificate engine", "the order is not finished", func(*durablejobs.Job) error { return nil })
		if err != nil && !errors.Is(err, durablejobs.ErrReplay) { // ErrReplay: another replica was first
			return err
		}
	}
	_, err = e.DB.Pool.Exec(ctx, `DELETE FROM "`+orderTable+`" o WHERE (doc->>'endedAt')::timestamptz < clock_timestamp()-interval '30 days'
	 AND coalesce((doc->>'notAfter')::timestamptz < clock_timestamp()-interval '30 days', true)
	 AND NOT EXISTS (SELECT 1 FROM durable_job j WHERE j.kind=$1 AND j.key=o.id AND j.state<>'succeeded')`, durablejobs.CertificateIssue)
	return err
}
