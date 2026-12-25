package acme

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mholt/acmez/v3"
	proto "github.com/mholt/acmez/v3/acme"

	"github.com/mutex-solutions/proxcloud/internal/durablejobs"
	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/pkg/textcrypt"
)

const (
	callLimit   = 15 * time.Minute // of one try
	dbLimit     = 30 * time.Second
	caaAgain    = 5 * time.Minute
	limitedFor  = time.Hour // when the authority names no time
	cleanTries  = 5
	addLimit    = time.Minute  // of one AddTXT
	landsFor    = 2 * addLimit // after that a DNS server has done or dropped what it was sent in time
	removesFor  = 2 * dbLimit  // the same for one RemoveTXT, which has dbLimit
	reasonLimit = "authority_limit"
)

// txtWait is how long a try waits for its TXT values to show at the resolvers. Then the authority looks: a resolver that was
// asked too early remembers "no such name" for a while. A var for the tests.
var txtWait = 90 * time.Second

var (
	errCancelled = errors.New("the order was cancelled")
	// errNotExempt ends a try that was started as exempt and is not: the authority has a replacement already. The next one
	// is counted, and waits its turn.
	errNotExempt = errors.New("the certificate was replaced before")
	errRemoving  = errors.New("another try's removal of the same value is on its way")
)

// save changes the order in a transaction that commits only while this run still has the job. change sees the row as it is
// now; when it fails, neither the row nor o changes.
func (e *Engine) save(ctx context.Context, j *durablejobs.Job, o *Order, change func(tc context.Context, now time.Time) error) error {
	old := *o
	err := e.Jobs.Checkpoint(ctx, j, func(tc context.Context) error {
		if err := e.lock(tc, old.CertificateID); err != nil {
			return err
		}
		var row Order
		found, err := e.orders().GetForUpdate(tc, old.ID, &row)
		if err != nil {
			return err
		}
		if !found {
			return errors.New("the order's row is gone")
		}
		*o = row
		now, err := e.clock(tc)
		if err != nil {
			return err
		}
		if err := change(tc, now); err != nil {
			return err
		}
		_, err = e.orders().Replace(tc, o.ID, o)
		return err
	})
	if err != nil {
		*o = old
	}
	return err
}

// detached is for what has to be written down also when the process stops.
func detached(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), dbLimit)
}

// run is one run of an order's job.
func (e *Engine) run(ctx context.Context, j *durablejobs.Job) error {
	var o Order
	found, err := e.orders().Get(ctx, j.Key, &o)
	if err != nil {
		return err
	}
	if !found {
		return e.Jobs.Complete(ctx, j, nil)
	}
	if o.Result == "" && o.StartedAt != nil { // the run that started it stopped
		if err := e.again(ctx, j, &o, Stopped, hold{}, false); err != nil {
			return err
		}
	}
	if o.Result != "" {
		return e.tidy(ctx, j, &o)
	}
	if o.NextTryAt != nil && !looksAgain(o.Reason) {
		now, err := e.clock(ctx)
		if err != nil {
			return err
		}
		if wait := o.NextTryAt.Sub(now); wait > 0 {
			return e.sleep(ctx, j, wait, o.Reason)
		}
	}
	return e.try(ctx, j, &o)
}

// sleep gives the job back for wait, an hour at most: the row says until when.
func (e *Engine) sleep(ctx context.Context, j *durablejobs.Job, wait time.Duration, code string) error {
	ctx, cancel := detached(ctx)
	defer cancel()
	return e.Jobs.Defer(ctx, j, min(max(wait, time.Second), time.Hour), code)
}

// wait leaves an order that has not started where it is, with the reason.
func (e *Engine) wait(ctx context.Context, j *durablejobs.Job, o *Order, h hold, failed bool) error {
	dctx, cancel := detached(ctx)
	defer cancel()
	if err := e.save(dctx, j, o, func(_ context.Context, now time.Time) error { o.hold(h, failed, now); return nil }); err != nil {
		return err
	}
	return e.sleep(ctx, j, h.delay, h.reason)
}

func (o *Order) hold(h hold, failed bool, now time.Time) {
	o.Reason, o.FullDomain, o.Message, o.Records, o.NextTryAt = h.reason, h.domain, h.message, h.records, nil
	if h.delay > 0 {
		at := now.Add(h.delay)
		o.NextTryAt = &at
	}
	if failed {
		o.Failures++
	}
}

// again ends a try that started, and queues the next one in the same transaction.
func (e *Engine) again(ctx context.Context, j *durablejobs.Job, o *Order, result string, h hold, failed bool) error {
	ctx, cancel := detached(ctx)
	defer cancel()
	return e.save(ctx, j, o, func(tc context.Context, now time.Time) error {
		if o.Result != "" { // cancelled meanwhile
			return nil
		}
		next := &Order{ID: pgdoc.NewID(), CertificateID: o.CertificateID, Owner: o.Owner, Authority: o.Authority, Names: o.Names, Domains: o.Domains,
			KeyType: o.KeyType, BaseGeneration: o.BaseGeneration, Replaces: o.Replaces, Try: o.Try + 1, Failures: o.Failures, CreatedAt: now}
		next.hold(h, failed, now)
		if h.unlinked {
			next.Replaces = ""
		}
		o.Result, o.EndedAt, o.Reason, o.Message = result, &now, h.reason, h.message
		return e.insert(tc, next)
	})
}

// failure is a hold of 1, 2, 4, 8, 16, then 24 hours.
func failure(o *Order, reason, message string) hold {
	return hold{reason: reason, message: message, delay: min(time.Hour<<min(o.Failures, 5), 24*time.Hour)}
}

// others looks for v in the other rows. An authority answers a new order for the same names with the one that is still
// pending, so tries, and certificates of one owner, can have the same value: atWork when an open order has it, removing when
// a row's removal of it may still take effect. Whoever writes or removes v asks first, in the transaction in which it says so
// in its own row; the lock on the value lasts until that commits.
func (e *Engine) others(tc context.Context, o *Order, v TXTValue, now time.Time) (atWork, removing bool, err error) {
	if err := e.DB.LockXact(tc, "acme-txt:"+v.Value); err != nil {
		return false, false, err
	}
	tx, err := e.DB.Tx(tc)
	if err != nil {
		return false, false, err
	}
	// ponytail: reads the whole table, as limit does
	err = tx.QueryRow(tc, `SELECT coalesce(bool_or(NOT o.doc ? 'result'), false), coalesce(bool_or((t->>'removingUntil')::timestamptz > $4), false)
	 FROM "`+orderTable+`" o, jsonb_array_elements(o.doc->'txt') t WHERE o.id<>$1 AND t->>'fqdn'=$2 AND t->>'value'=$3`,
		o.ID, v.FQDN, v.Value, now).Scan(&atWork, &removing)
	return atWork, removing, err
}

// claim says in the row that v is about to be removed. It refuses while another open order needs v, and when the row does not
// name it. ctx is the removal's too: its time has to run before RemovingUntil is taken.
func (e *Engine) claim(ctx context.Context, j *durablejobs.Job, o *Order, v *TXTValue) (ok bool, err error) {
	err = e.save(ctx, j, o, func(tc context.Context, now time.Time) error {
		ok = false
		i := slices.IndexFunc(o.TXT, v.same)
		if i < 0 {
			return nil
		}
		atWork, _, err := e.others(tc, o, *v, now)
		if err != nil || atWork {
			return err
		}
		v.RemovingUntil = now.Add(removesFor)
		o.TXT[i].RemovingUntil, ok = v.RemovingUntil, true
		return nil
	})
	return ok && err == nil, err
}

// tidy removes the TXT values an ended try left, and then ends its job. A value whose write was cut off is removed at once
// and once more when the write can no longer land: the run that sent it may have been stopped in the middle of it. One that
// another order needs now stays, and is looked at again: the late write may land after that order has cleaned up.
func (e *Engine) tidy(ctx context.Context, j *durablejobs.Job, o *Order) error {
	cctx, cancel := detached(ctx)
	now, err := e.clock(cctx)
	cancel()
	if err != nil {
		return err
	}
	var left []TXTValue
	pause := time.Duration(0)
	for _, v := range o.TXT {
		if v.Tries < cleanTries {
			rctx, cancel := context.WithTimeout(ctx, dbLimit)
			ok, err := e.claim(rctx, j, o, &v)
			if err != nil && ctx.Err() == nil {
				cancel()
				return err
			}
			if ok {
				err = e.TXT.RemoveTXT(rctx, o.Owner, dnsOwner(o), v.FQDN, v.Value)
			}
			cancel()
			if ctx.Err() != nil {
				return e.sleep(ctx, j, 0, "stopped")
			}
			lands := v.LandsUntil.Sub(now)
			switch {
			case !ok:
				pause = max(pause, time.Minute)
			case err == nil && lands <= 0:
				continue
			case err == nil:
				v.RemovingUntil = time.Time{}
			default:
				v.Tries++
				slog.Warn("certificate order: a TXT value is not removed yet", "order", o.ID, "record", v.FQDN, "tries", v.Tries)
				if v.Tries < cleanTries {
					pause = max(pause, []time.Duration{time.Minute, 10 * time.Minute, time.Hour, time.Hour}[v.Tries-1])
				}
			}
			pause = max(pause, lands)
		}
		left = append(left, v)
	}
	dctx, cancel := detached(ctx)
	defer cancel()
	if len(o.TXT) > 0 {
		if err := e.save(dctx, j, o, func(context.Context, time.Time) error { o.TXT = left; return nil }); err != nil {
			return err
		}
	}
	if pause > 0 {
		return e.sleep(ctx, j, pause, "txt_left")
	}
	return e.Jobs.Complete(dctx, j, nil)
}

// dnsOwner is how the values of a certificate are named to the TXT writer.
func dnsOwner(o *Order) string { return "cert/" + o.CertificateID }

// try is an order from its account to its certificate.
func (e *Engine) try(ctx context.Context, j *durablejobs.Job, o *Order) error {
	auth, ok := e.authority(o.Authority)
	if !ok {
		return e.wait(ctx, j, o, failure(o, "authority_unknown", "This certificate authority is not set up on this portal any more"), true)
	}
	t := &attempt{e: e, j: j, o: o, next: http.DefaultTransport}
	if auth.Roots != nil {
		own := http.DefaultTransport.(*http.Transport).Clone()
		own.TLSClientConfig = &tls.Config{RootCAs: auth.Roots, MinVersion: tls.VersionTLS12}
		defer own.CloseIdleConnections()
		t.next = own
	}
	client := &proto.Client{Directory: auth.Directory, UserAgent: "ProxCloud", HTTPClient: &http.Client{Transport: t, Timeout: 30 * time.Second}}

	// Nothing counts yet, so whatever goes wrong here leaves the order as it is.
	prepare, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	dir, err := client.GetDirectory(prepare)
	var acct proto.Account
	if err == nil {
		acct, err = e.account(prepare, o.Owner, auth, client)
	}
	if ctx.Err() != nil {
		return e.sleep(ctx, j, 0, "stopped")
	}
	if err != nil {
		h, failed := t.explain(err)
		slog.Warn("certificate order: no account at the authority", "order", o.ID, "authority", auth.ID, "reason", h.reason, "status", status(err))
		return e.wait(ctx, j, o, h, failed)
	}
	if dir.Meta != nil {
		if lines := e.caaMissing(prepare, dir.Meta.CAAIdentities, acct.Location, o.Names); len(lines) > 0 {
			return e.wait(ctx, j, o, hold{reason: reasonCAA, records: lines, delay: caaAgain,
				message: "The CAA records of the domain do not let this authority issue the certificate. Add the record shown here"}, false)
		}
	}
	old, h, err := e.begin(ctx, j, o)
	switch {
	case errors.Is(err, errCancelled):
		return e.tidy(ctx, j, o)
	case err != nil:
		return err
	case h != nil:
		return e.sleep(ctx, j, h.delay, h.reason)
	}

	chain, key, err := t.obtain(ctx, auth, client, acct, old)
	if err == nil {
		err = e.publish(ctx, j, o, chain, key)
	}
	if err != nil {
		err = t.end(ctx, err)
	}
	if err != nil {
		return err
	}
	return e.tidy(ctx, j, o)
}

// begin starts the order, or answers what holds it. Both are decided and stored under the locks of the limits. old is the
// certificate the order replaces, if any.
func (e *Engine) begin(ctx context.Context, j *durablejobs.Job, o *Order) (old *x509.Certificate, h *hold, err error) {
	site, err := e.Site(ctx)
	if err != nil {
		return nil, nil, err
	}
	err = e.save(ctx, j, o, func(tc context.Context, now time.Time) error {
		if o.Result != "" {
			return errCancelled
		}
		var err error
		if old, err = e.replaced(tc, o, now); err != nil {
			return err
		}
		if old == nil {
			o.Replaces = ""
		}
		o.Exempt = o.Exempt && old != nil && now.Before(*o.WindowEnd)
		if h, err = e.limit(tc, o, site, now); err != nil {
			return err
		}
		if h != nil {
			o.hold(*h, false, now)
			return nil
		}
		o.hold(hold{}, false, now)
		o.StartedAt = &now
		return nil
	})
	return old, h, err
}

// replaced is the certificate the order renews; nil when there is none, or it ended or is gone since the order was asked for.
func (e *Engine) replaced(tc context.Context, o *Order, now time.Time) (*x509.Certificate, error) {
	if o.Replaces == "" {
		return nil, nil
	}
	var old Order
	found, err := e.orders().Get(tc, o.Replaces, &old)
	if err != nil {
		return nil, err
	}
	b, _ := pem.Decode([]byte(old.Chain))
	if !found || b == nil || old.NotAfter == nil || !now.Before(*old.NotAfter) {
		return nil, nil
	}
	leaf, err := x509.ParseCertificate(b.Bytes)
	if err != nil {
		return nil, nil
	}
	return leaf, nil
}

// attempt is what the ACME library asks during an order: it writes the proof (acmez.Solver), hands out the request for the
// certificate (acmez.CSRSource) and sees the authority's answers (http.RoundTripper). The library calls one at a time.
type attempt struct {
	e    *Engine
	j    *durablejobs.Job
	o    *Order
	next http.RoundTripper

	commit     func() bool // ends the time in which a stop of the process stops the try; false when it stopped already
	keyPEM     string
	asked      bool          // a proof was asked for
	landed     []string      // the TXT values whose write was answered with success
	until      time.Time     // how long to wait for the TXT values
	replaced   bool          // the authority said that the old certificate has a replacement
	retryAfter time.Duration // what the last refusal said
}

func (t *attempt) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := t.next.RoundTrip(r)
	if err != nil {
		return resp, err
	}
	switch resp.StatusCode {
	case http.StatusConflict: // of the order only alreadyReplaced (RFC 9773, 5); the library then orders without it, silently
		t.replaced = true
	case http.StatusTooManyRequests, http.StatusServiceUnavailable:
		t.retryAfter = 0
		if s := resp.Header.Get("Retry-After"); s != "" {
			if n, err := strconv.Atoi(s); err == nil {
				t.retryAfter = time.Duration(n) * time.Second
			} else if at, err := http.ParseTime(s); err == nil {
				t.retryAfter = time.Until(at)
			}
		}
	}
	return resp, nil
}

func (t *attempt) Present(ctx context.Context, c proto.Challenge) error {
	t.asked = true
	v := TXTValue{FQDN: c.DNS01TXTRecordName(), Value: c.DNS01KeyAuthorization()}
	for {
		err := t.write(ctx, v)
		if !errors.Is(err, errRemoving) {
			return err
		}
		select { // for removesFor at most
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

func (t *attempt) write(ctx context.Context, v TXTValue) error {
	// The time starts to run before LandsUntil is taken: a process that is frozen anywhere from here on wakes up with ctx ended.
	ctx, cancel := context.WithTimeout(ctx, addLimit)
	defer cancel()
	if err := t.e.save(ctx, t.j, t.o, func(tc context.Context, now time.Time) error {
		if t.o.Result != "" {
			return errCancelled
		}
		_, removing, err := t.e.others(tc, t.o, v, now)
		if err != nil {
			return err
		}
		if removing {
			return errRemoving
		}
		v.LandsUntil = now.Add(landsFor)
		t.o.TXT = append(t.o.TXT, v)
		return nil
	}); err != nil {
		return portalError{"database", err}
	}
	if err := t.e.TXT.AddTXT(ctx, t.o.Owner, dnsOwner(t.o), v.FQDN, v.Value); err != nil {
		return writeError{err}
	}
	t.landed = append(t.landed, v.Value)
	t.until = time.Now().Add(txtWait)
	return nil
}

// portalError is a fault on this side, before there is a certificate. reason names it in the row and in the log.
type portalError struct {
	reason string
	error
}

func (p portalError) Unwrap() error { return p.error }

type writeError struct{ error }

func (w writeError) Unwrap() error { return w.error }

func (t *attempt) Wait(ctx context.Context, c proto.Challenge) error {
	for !t.e.visible(ctx, c.DNS01TXTRecordName(), c.DNS01KeyAuthorization()) && time.Now().Before(t.until) {
		select {
		case <-ctx.Done():
		case <-time.After(min(5*time.Second, txtWait/10)):
		}
		if ctx.Err() != nil {
			break
		}
	}
	return ctx.Err()
}

// CleanUp removes the value also when the process stops. What it cannot remove stays in the row, and so does a value whose
// write failed: it may have reached the DNS server and land later. tidy goes on with both. A run that has lost its job
// removes nothing: the next try may have the same value by now, and the row names what this one wrote.
func (t *attempt) CleanUp(ctx context.Context, c proto.Challenge) error {
	ctx, cancel := detached(ctx)
	defer cancel()
	v := TXTValue{FQDN: c.DNS01TXTRecordName(), Value: c.DNS01KeyAuthorization()}
	if ok, err := t.e.claim(ctx, t.j, t.o, &v); err != nil || !ok {
		return err
	}
	if err := t.e.TXT.RemoveTXT(ctx, t.o.Owner, dnsOwner(t.o), v.FQDN, v.Value); err != nil || !slices.Contains(t.landed, v.Value) {
		return err
	}
	return t.e.save(ctx, t.j, t.o, func(context.Context, time.Time) error {
		t.o.TXT = slices.DeleteFunc(t.o.TXT, v.same)
		return nil
	})
}

// CSR is asked for once, directly before the order is finalized. It stores FinalizingAt first, and refuses when the process
// stops, when another one may have the job, or when the order was cancelled.
func (t *attempt) CSR(ctx context.Context, _ []proto.Identifier) (*x509.CertificateRequest, error) {
	key, keyPEM, err := newKey(t.o.KeyType)
	if err != nil {
		return nil, err
	}
	csr, err := acmez.NewCSR(key, t.o.Names)
	if err != nil {
		return nil, err
	}
	if !t.commit() {
		return nil, context.Canceled
	}
	ctx, cancel := detached(ctx)
	defer cancel()
	err = t.e.save(ctx, t.j, t.o, func(_ context.Context, now time.Time) error {
		if t.o.Result != "" {
			return errCancelled
		}
		if t.o.Exempt && t.replaced {
			return errNotExempt
		}
		t.o.FinalizingAt = &now
		return nil
	})
	if err != nil {
		return nil, portalError{"database", err}
	}
	t.keyPEM = keyPEM
	return csr, nil
}

// obtain makes the one call of the library. Until the order is finalized it ends with ctx; from then on it runs to its end,
// since the certificate counts and its key is here alone.
func (t *attempt) obtain(ctx context.Context, auth *Authority, client *proto.Client, acct proto.Account, old *x509.Certificate) (chain, key string, err error) {
	call, cancel := context.WithTimeout(context.WithoutCancel(ctx), callLimit)
	defer cancel()
	t.commit = context.AfterFunc(ctx, cancel)
	defer t.commit()
	defer func() { // of the library, on an answer nobody thought of: a failed try like any other, not the end of the process
		if p := recover(); p != nil {
			// The stack has no text of the panic in it.
			slog.Error("certificate order: panic", "order", t.o.ID, "stack", string(debug.Stack()))
			err = portalError{"panic", errors.New("panic")}
		}
	}()
	params := acmez.OrderParameters{Account: acct, CSR: t, Replaces: old}
	for _, n := range t.o.Names {
		params.Identifiers = append(params.Identifiers, proto.Identifier{Type: "dns", Value: n})
	}
	acme := acmez.Client{Client: client, ChallengeSolvers: map[string]acmez.Solver{proto.ChallengeTypeDNS01: t}}
	chains, err := acme.ObtainCertificate(call, params)
	if err != nil {
		return "", "", err
	}
	if len(chains) == 0 {
		return "", "", errors.New("no certificate in the answer")
	}
	chain = string(chains[0].ChainPEM)
	if err := t.e.check(auth, t.o.Names, chain, t.keyPEM); err != nil {
		return "", "", badCertificate{err}
	}
	return chain, t.keyPEM, nil
}

type badCertificate struct{ error }

// check says what is wrong with new content. The old one stays then.
func (e *Engine) check(auth *Authority, names []string, chainPEM, keyPEM string) error {
	pair, err := tls.X509KeyPair([]byte(chainPEM), []byte(keyPEM)) // the key fits
	if err != nil {
		return err
	}
	leaf, now := pair.Leaf, time.Now()
	switch {
	case now.Before(leaf.NotBefore) || now.After(leaf.NotAfter):
		return errors.New("it is not valid now")
	case leaf.IsCA:
		return errors.New("it is an authority's own")
	}
	for _, n := range names {
		if !slices.Contains(leaf.DNSNames, n) {
			return fmt.Errorf("it does not name %s", n)
		}
	}
	if !auth.Public {
		return nil
	}
	between := x509.NewCertPool()
	for _, der := range pair.Certificate[1:] {
		if c, err := x509.ParseCertificate(der); err == nil {
			between.AddCert(c)
		}
	}
	_, err = leaf.Verify(x509.VerifyOptions{Roots: e.publicRoots, Intermediates: between, CurrentTime: now})
	return err
}

// publish stores the certificate and ends the try, in one transaction. The database may be away for a moment, and the key is
// here alone: it is tried again for a while, as long as the job is this run's.
func (e *Engine) publish(ctx context.Context, j *durablejobs.Job, o *Order, chain, key string) error {
	b, _ := pem.Decode([]byte(chain))
	leaf, err := x509.ParseCertificate(b.Bytes)
	if err != nil {
		return err
	}
	end := leaf.NotAfter.UTC()
	store := func(result string, content bool) error {
		dctx, cancel := detached(ctx)
		defer cancel()
		return e.save(dctx, j, o, func(tc context.Context, now time.Time) error {
			o.Chain, o.NotAfter = chain, &end
			if o.Result != "" { // cancelled: nobody wants it, but it exists
				return nil
			}
			o.Result, o.EndedAt = result, &now
			if content {
				return e.Publish(tc, o, chain, key)
			}
			return nil
		})
	}
	for n := 1; ; n++ {
		if err = store(Issued, true); errors.Is(err, ErrSuperseded) {
			return store(Superseded, false)
		}
		if err == nil || errors.Is(err, durablejobs.ErrLeaseLost) {
			return err
		}
		if durablejobs.LeaseLost(ctx) || n == 10 {
			return storeError{err}
		}
		slog.Warn("certificate order: the certificate is not stored yet", "order", o.ID, "try", n)
		time.Sleep(min(time.Duration(n)*time.Second, e.Lease/10))
	}
}

type storeError struct{ error }

// end is what becomes of a try that gave no certificate.
func (t *attempt) end(ctx context.Context, err error) error {
	switch {
	case errors.Is(err, durablejobs.ErrLeaseLost) || durablejobs.LeaseLost(ctx):
		return durablejobs.ErrLeaseLost // whoever has the job now ends the try
	case errors.Is(err, errCancelled):
		return t.e.again(ctx, t.j, t.o, Stopped, hold{}, false) // only reads the row, which has its result
	case errors.Is(err, errNotExempt):
		return t.e.again(ctx, t.j, t.o, Stopped, hold{unlinked: true}, false)
	case ctx.Err() != nil && t.o.FinalizingAt == nil:
		return t.e.again(ctx, t.j, t.o, Stopped, hold{}, false)
	}
	h, failed := t.explain(err)
	slog.Warn("certificate order: failed", "order", t.o.ID, "certificate", t.o.CertificateID, "authority", t.o.Authority, "reason", h.reason, "status", status(err))
	p := problem(err)
	// Refused before any proof was asked for: that can be about the old certificate, which an authority that began anew does
	// not know. The next try names none.
	h.unlinked = failed && p != nil && !t.asked && t.o.FinalizingAt == nil
	if p != nil && p.Type == proto.ProblemTypeAccountDoesNotExist {
		dctx, cancel := detached(ctx)
		defer cancel()
		if err := t.e.forgetAccount(dctx, t.o.Owner, t.o.Authority); err != nil {
			return err
		}
	}
	if failed {
		return t.e.again(ctx, t.j, t.o, Failed, h, true)
	}
	return t.e.again(ctx, t.j, t.o, Limited, h, false)
}

// problem is the authority's own answer in err. The library passes it on as a value or as a pointer.
func problem(err error) *proto.Problem {
	var v proto.Problem
	if errors.As(err, &v) {
		return &v
	}
	var p *proto.Problem
	if errors.As(err, &p) {
		return p
	}
	return nil
}

// status is the HTTP status of the authority's refusal, 0 without one. The log gets this and the reason only: the words of
// an authority or of a DNS provider belong to nobody's log.
func status(err error) int {
	if p := problem(err); p != nil {
		return p.Status
	}
	return 0
}

// explain turns an error into a fixed sentence and the time of the next try. failed is false for a limit of the authority,
// which is waited for and is no failure.
func (t *attempt) explain(err error) (h hold, failed bool) {
	p := problem(err)
	fail := func(reason, message string) (hold, bool) { return failure(t.o, reason, message), true }
	var bad badCertificate
	var write writeError
	var store storeError
	var own portalError
	switch {
	case errors.As(err, &own):
		return fail(own.reason, "The portal has a fault of its own, and could not go on with the order")
	case errors.As(err, &bad):
		return fail("bad_certificate", "The authority answered with a certificate that does not fit. It was not used")
	case errors.As(err, &write):
		return fail("dns_write", "The proof could not be written into the DNS of the domain")
	case errors.As(err, &store):
		return fail("not_stored", "The new certificate could not be stored")
	case errors.Is(err, textcrypt.ErrBlobKey) || errors.Is(err, textcrypt.ErrBlob):
		return fail("no_portal_key", "The portal cannot open its key for the certificate authority: its encryption key is missing or was changed")
	case p == nil:
		return fail("unreachable", "The certificate authority could not be asked, or its answer did not come")
	}
	switch p.Type {
	case proto.ProblemTypeRateLimited:
		wait := t.retryAfter
		if wait <= 0 {
			wait = limitedFor
		}
		return hold{reason: reasonLimit, message: "The certificate authority takes no more orders for now", delay: min(max(wait, time.Minute), 8*24*time.Hour)}, false
	case proto.ProblemTypeUnauthorized, proto.ProblemTypeDNS, proto.ProblemTypeIncorrectResponse, proto.ProblemTypeConnection:
		where := "one of the names"
		if a, ok := p.Resource.(proto.Authorization); ok && slices.ContainsFunc(t.o.Names, func(n string) bool { return strings.TrimPrefix(n, "*.") == a.Identifier.Value }) {
			where = a.Identifier.Value
		}
		return fail("not_proved", "The authority did not find the proof in the DNS of "+where)
	case proto.ProblemTypeCAA:
		return fail("caa_refused", "The CAA records of the domain do not let this authority issue the certificate")
	case proto.ProblemTypeRejectedIdentifier, proto.ProblemTypeUnsupportedIdentifier:
		return fail("name_refused", "The authority makes no certificates for one of these names")
	case proto.ProblemTypeServerInternal:
		return fail("authority_error", "The certificate authority has a fault of its own")
	}
	return fail("refused", "The certificate authority refused the order")
}
