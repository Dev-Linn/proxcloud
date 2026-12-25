package acme

import (
	"context"
	"crypto/x509"
	"encoding/binary"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/letsencrypt/pebble/v2/ca"
	pebbledb "github.com/letsencrypt/pebble/v2/db"
	"github.com/letsencrypt/pebble/v2/va"
	"github.com/letsencrypt/pebble/v2/wfe"
	"golang.org/x/net/dns/dnsmessage"

	"github.com/mutex-solutions/proxcloud/internal/durablejobs"
	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/pkg/textcrypt"
)

// The tests run the engine against Pebble, Let's Encrypt's test authority, in this process on 127.0.0.1, against a small
// DNS server that Pebble and the engine both ask, and against a real PostgreSQL: TEMPLATEUPDATES_TEST_POSTGRES, the
// loopback DSN the unit test job of CI sets for all such tests. A database of its own is made and dropped.

func init() { txtWait = time.Second }

func pgFixture(t *testing.T) (*pgdoc.DB, *durablejobs.Store) {
	t.Helper()
	dsn := os.Getenv("TEMPLATEUPDATES_TEST_POSTGRES")
	if dsn == "" {
		t.Skip("set TEMPLATEUPDATES_TEST_POSTGRES to a disposable loopback PostgreSQL DSN")
	}
	u, err := url.Parse(dsn)
	if err != nil || u.Hostname() != "127.0.0.1" || u.Port() == "" {
		t.Fatal("TEMPLATEUPDATES_TEST_POSTGRES must be an explicit loopback PostgreSQL URL")
	}
	ctx := context.Background()
	admin, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	name := "acme_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err = admin.Exec(ctx, "CREATE DATABASE "+pgx.Identifier{name}.Sanitize()); err != nil {
		admin.Close()
		t.Fatal(err)
	}
	u.Path = "/" + name
	db, err := pgdoc.Connect(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = db.Close(ctx)
		_, _ = admin.Exec(ctx, "DROP DATABASE "+pgx.Identifier{name}.Sanitize()+" WITH (FORCE)")
		admin.Close()
	})
	jobs := durablejobs.New(db)
	if err := jobs.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	return db, jobs
}

// testDNS is a DNS server over TCP and the TXT writer of the tests.
type testDNS struct {
	addr string

	mu      sync.Mutex
	txt     map[string][]string
	caa     map[string][]string // `issue ca.test`
	alias   map[string]string   // name → its CNAME
	broken  map[string]bool     // SERVFAIL for the name
	refuse  map[string]error    // project → AddTXT and RemoveTXT fail
	stuck   error               // RemoveTXT fails
	lie     bool                // AddTXT writes nothing and says it did
	most    int                 // values the engine had at one name at the same time
	adding  func()              // before a value is written, also when the engine has stopped to wait for it
	added   func(fqdn string)   // after a value was written
	removal func()              // before a value is removed
}

func newTestDNS(t *testing.T) *testDNS {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	d := &testDNS{addr: l.Addr().String(), txt: map[string][]string{}, caa: map[string][]string{}, alias: map[string]string{}, broken: map[string]bool{}, refuse: map[string]error{}}
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				d.serve(c)
			}()
		}
	}()
	return d
}

func (d *testDNS) serve(c net.Conn) {
	var size [2]byte
	if _, err := io.ReadFull(c, size[:]); err != nil {
		return
	}
	wire := make([]byte, binary.BigEndian.Uint16(size[:]))
	if _, err := io.ReadFull(c, wire); err != nil {
		return
	}
	var q dnsmessage.Message
	if q.Unpack(wire) != nil {
		return
	}
	d.mu.Lock()
	ask := q.Questions[0]
	name := strings.TrimSuffix(strings.ToLower(ask.Name.String()), ".")
	a := dnsmessage.Message{Header: dnsmessage.Header{ID: q.ID, Response: true, RecursionAvailable: true}, Questions: q.Questions}
	h := dnsmessage.ResourceHeader{Name: ask.Name, Type: ask.Type, Class: dnsmessage.ClassINET}
	if to, ok := d.alias[name]; ok {
		target := dnsmessage.MustNewName(to + ".")
		a.Answers = append(a.Answers, dnsmessage.Resource{Header: dnsmessage.ResourceHeader{Name: ask.Name, Type: dnsmessage.TypeCNAME, Class: dnsmessage.ClassINET},
			Body: &dnsmessage.CNAMEResource{CNAME: target}})
		name, h.Name = to, target
	}
	if d.broken[name] {
		a.RCode = dnsmessage.RCodeServerFailure
	}
	switch ask.Type {
	case dnsmessage.TypeTXT:
		for _, v := range d.txt[name] {
			a.Answers = append(a.Answers, dnsmessage.Resource{Header: h, Body: &dnsmessage.TXTResource{TXT: []string{v}}})
		}
	case typeCAA:
		for _, v := range d.caa[name] {
			tag, value, _ := strings.Cut(v, " ")
			data := append([]byte{0, byte(len(tag))}, tag+value...)
			a.Answers = append(a.Answers, dnsmessage.Resource{Header: h, Body: &dnsmessage.UnknownResource{Type: typeCAA, Data: data}})
		}
	}
	d.mu.Unlock()
	if wire, err := a.Pack(); err == nil {
		_, _ = c.Write(append(binary.BigEndian.AppendUint16(nil, uint16(len(wire))), wire...))
	}
}

func (d *testDNS) AddTXT(_ context.Context, project, _, fqdn, value string) error {
	d.mu.Lock()
	before := d.adding
	d.mu.Unlock()
	if before != nil {
		before()
	}
	d.mu.Lock()
	err, hook := d.refuse[project], d.added
	if err == nil && !d.lie {
		if !slices.Contains(d.txt[fqdn], value) {
			d.txt[fqdn] = append(d.txt[fqdn], value)
		}
		d.most = max(d.most, len(d.txt[fqdn]))
	}
	d.mu.Unlock()
	if hook != nil {
		hook(fqdn)
	}
	return err
}

func (d *testDNS) RemoveTXT(_ context.Context, project, _, fqdn, value string) error {
	d.mu.Lock()
	hook := d.removal
	d.mu.Unlock()
	if hook != nil {
		hook()
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.stuck != nil {
		return d.stuck
	}
	d.txt[fqdn] = slices.DeleteFunc(d.txt[fqdn], func(v string) bool { return v == value })
	return d.refuse[project]
}

func (d *testDNS) set(change func()) {
	d.mu.Lock()
	defer d.mu.Unlock()
	change()
}

func (d *testDNS) values(fqdn string) []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.txt[fqdn])
}

// pebble makes a test authority that knows nothing. reuse is how often, in percent, it skips the challenge for a name the
// same account proved before.
func pebble(dns string, reuse int) (http.Handler, *x509.Certificate) {
	_ = os.Setenv("PEBBLE_VA_NOSLEEP", "1")
	_ = os.Setenv("PEBBLE_AUTHZREUSE", strconv.Itoa(reuse))
	quiet := log.New(io.Discard, "", 0)
	db := pebbledb.NewMemoryStore()
	issuer := ca.New(quiet, db, "", "ecdsa", 0, 1, map[string]ca.Profile{"default": {Description: "test"}})
	front := wfe.New(quiet, db, va.New(quiet, 0, 0, true, dns, db), issuer, []string{"ca.test"}, true, false, 0, 0)
	return front.Handler(), issuer.GetRootCert(0).Cert
}

const testAuthority = "test"

// site is an engine with all it needs. The authority sits behind a handler that counts and can be stopped at a request.
type site struct {
	*Engine
	t         *testing.T
	dns       *testDNS
	limits    Site
	published atomic.Int32
	finalized atomic.Int32 // orders the authority made a certificate for

	mu     sync.Mutex
	ca     http.Handler
	before func(w http.ResponseWriter, r *http.Request) bool // true: answered
	after  func(r *http.Request)
}

func newSite(t *testing.T, reuse int) *site {
	t.Helper()
	db, jobs := pgFixture(t)
	s := &site{t: t, dns: newTestDNS(t)}
	var root *x509.Certificate
	s.ca, root = pebble(s.dns.addr, reuse)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		h, before, after := s.ca, s.before, s.after
		s.mu.Unlock()
		if before != nil && before(w, r) {
			return
		}
		seen := &statusWriter{ResponseWriter: w}
		h.ServeHTTP(seen, r)
		if strings.HasPrefix(r.URL.Path, "/finalize-order/") && seen.status < 300 {
			s.finalized.Add(1)
		}
		if after != nil {
			after(r)
		}
	}))
	t.Cleanup(srv.Close)
	keys, err := textcrypt.NewBlobKeys("v1", map[string]string{"v1": strings.Repeat("k", 32)})
	if err != nil {
		t.Fatal(err)
	}
	trust, public := x509.NewCertPool(), x509.NewCertPool()
	trust.AddCert(srv.Certificate())
	public.AddCert(root)
	s.Engine = &Engine{DB: db, Jobs: jobs, Keys: keys, TXT: s.dns, Resolvers: []string{s.dns.addr}, Workers: 2, Poll: 20 * time.Millisecond,
		Lease: 30 * time.Second, publicRoots: public, Publish: s.publishTest, Site: func(context.Context) (Site, error) { return s.limits, nil },
		Authorities: []Authority{{ID: testAuthority, Directory: srv.URL + wfe.DirectoryPath, Roots: trust}}}
	if err := s.Ensure(t.Context()); err != nil {
		t.Fatal(err)
	}
	return s
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(n int) { w.status = n; w.ResponseWriter.WriteHeader(n) }

func (s *site) hook(before func(http.ResponseWriter, *http.Request) bool, after func(*http.Request)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.before, s.after = before, after
}

// givesBack makes the authority answer every order after the first with the first one, as Let's Encrypt does with an order
// that is pending, and take a second request to look at the same proof. Pebble makes a new order, and refuses the request.
func (s *site) givesBack() {
	var mu sync.Mutex
	first := map[string]*httptest.ResponseRecorder{}
	s.hook(func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != "/order-plz" && !strings.HasPrefix(r.URL.Path, "/chalZ/") {
			return false
		}
		mu.Lock()
		defer mu.Unlock()
		a := first[r.URL.Path]
		if a == nil {
			a = httptest.NewRecorder()
			s.ca.ServeHTTP(a, r)
			if a.Code < 300 {
				first[r.URL.Path] = a
			}
		}
		for k, v := range a.Header() {
			if k != "Replay-Nonce" { // works once
				w.Header()[k] = v
			}
		}
		w.WriteHeader(a.Code)
		_, _ = w.Write(a.Body.Bytes())
		return true
	}, nil)
}

// testCertificate stands for the row of a certificate, which the engine does not know.
type testCertificate struct {
	Generation int64  `json:"generation"`
	Chain      string `json:"chain"`
	Key        string `json:"key"`
}

func (s *site) publishTest(tc context.Context, o *Order, chain, key string) error {
	ok, err := s.DB.C("testCertificate").SetFieldsOne(tc, pgdoc.M{"_id": o.CertificateID, "generation": o.BaseGeneration},
		pgdoc.M{"generation": o.BaseGeneration + 1, "chain": chain, "key": key}, nil)
	if err != nil {
		return err
	}
	if !ok {
		return ErrSuperseded
	}
	s.published.Add(1)
	return nil
}

func (s *site) certificate(id string) (c testCertificate) {
	s.t.Helper()
	if _, err := s.DB.C("testCertificate").Get(context.Background(), id, &c); err != nil {
		s.t.Fatal(err)
	}
	return c
}

// testWindow is for how long the authority of the tests asks for a renewal.
const testWindow = 24 * time.Hour

// ask starts an order for the certificate at the generation it has.
func (s *site) ask(owner, certificate string, window bool, names ...string) *Order {
	s.t.Helper()
	ctx := context.Background()
	certs := s.DB.C("testCertificate")
	if found, err := certs.Exists(ctx, pgdoc.M{"_id": certificate}); err != nil {
		s.t.Fatal(err)
	} else if !found {
		if err := certs.Upsert(ctx, certificate, testCertificate{}); err != nil {
			s.t.Fatal(err)
		}
	}
	var end time.Time
	if window {
		end = time.Now().Add(testWindow)
	}
	o, err := s.Start(ctx, Ask{CertificateID: certificate, Owner: owner, Authority: testAuthority, Names: names,
		BaseGeneration: s.certificate(certificate).Generation, WindowEnd: end})
	if err != nil {
		s.t.Fatal(err)
	}
	return o
}

// drain runs all that is due.
func (s *site) drain() {
	s.t.Helper()
	for range 60 {
		did, err := s.RunOnce(context.Background())
		if err != nil {
			s.t.Fatal(err)
		}
		if !did {
			return
		}
	}
	s.t.Fatal("the orders do not come to rest")
}

// rows are the tries of a certificate, oldest first.
func (s *site) rows(certificate string) (rows []Order) {
	s.t.Helper()
	if err := s.orders().Find(context.Background(), pgdoc.M{"certificateId": certificate}, &rows, pgdoc.Sort(pgdoc.AscK("try", pgdoc.KNum), pgdoc.AscK("createdAt", pgdoc.KTime))); err != nil {
		s.t.Fatal(err)
	}
	slices.SortStableFunc(rows, func(a, b Order) int { return a.CreatedAt.Compare(b.CreatedAt) })
	return rows
}

func (s *site) last(certificate string) Order {
	s.t.Helper()
	rows := s.rows(certificate)
	return rows[len(rows)-1]
}

// pass lets d go by: every time stored moves back by it.
func (s *site) pass(d time.Duration) {
	s.t.Helper()
	ctx := context.Background()
	var rows []Order
	if err := s.orders().Find(ctx, nil, &rows); err != nil {
		s.t.Fatal(err)
	}
	for _, o := range rows {
		o.CreatedAt = o.CreatedAt.Add(-d)
		for _, at := range []*time.Time{o.NextTryAt, o.StartedAt, o.FinalizingAt, o.EndedAt, o.WindowEnd} {
			if at != nil {
				*at = at.Add(-d)
			}
		}
		for i := range o.TXT {
			o.TXT[i].LandsUntil = o.TXT[i].LandsUntil.Add(-d)
			if !o.TXT[i].RemovingUntil.IsZero() {
				o.TXT[i].RemovingUntil = o.TXT[i].RemovingUntil.Add(-d)
			}
		}
		if _, err := s.orders().Replace(ctx, o.ID, o); err != nil {
			s.t.Fatal(err)
		}
	}
	s.exec(`UPDATE durable_job SET next_at=next_at-$1*interval '1 microsecond' WHERE state='pending'`, d.Microseconds())
}

func (s *site) exec(sql string, args ...any) {
	s.t.Helper()
	if _, err := s.DB.Pool.Exec(context.Background(), sql, args...); err != nil {
		s.t.Fatal(err)
	}
}

func (s *site) count(sql string, args ...any) (n int) {
	s.t.Helper()
	if err := s.DB.Pool.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		s.t.Fatal(err)
	}
	return n
}

// spentRows adds certificates that were made: one per age, for names and of owners of their own below domain.
func (s *site) spentRows(domain string, ages ...time.Duration) {
	s.t.Helper()
	for i, age := range ages {
		s.spentRow("others-"+strconv.Itoa(i), testAuthority, "n"+strconv.Itoa(i)+"."+domain, domain, age)
	}
}

func (s *site) spentRow(owner, authority, name, domain string, age time.Duration) {
	s.t.Helper()
	at := time.Now().UTC().Add(-age)
	if _, err := s.orders().InsertOne(context.Background(), Order{ID: pgdoc.NewID(), CertificateID: "made", Owner: owner, Authority: authority,
		Names: []string{name}, Domains: []string{domain}, Try: 1, CreatedAt: at, StartedAt: &at, FinalizingAt: &at, EndedAt: &at, Result: Issued}); err != nil {
		s.t.Fatal(err)
	}
}

// ages are n times the same age.
func ages(n int, age time.Duration) []time.Duration { return slices.Repeat([]time.Duration{age}, n) }

// asleep puts the order's job off, and awake makes it due.
func (s *site) asleep(o *Order) {
	s.exec(`UPDATE durable_job SET next_at=clock_timestamp()+interval '30 minutes' WHERE key=$1`, o.ID)
}
func (s *site) awake(o *Order) {
	s.exec(`UPDATE durable_job SET next_at=clock_timestamp() WHERE key=$1`, o.ID)
}

// logged collects what is logged from now until the test ends.
func logged(t *testing.T) func() string {
	t.Helper()
	var mu sync.Mutex
	var b strings.Builder
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(writer(func(p []byte) (int, error) {
		mu.Lock()
		defer mu.Unlock()
		return b.Write(p)
	}), nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	return func() string {
		mu.Lock()
		defer mu.Unlock()
		return b.String()
	}
}

type writer func([]byte) (int, error)

func (w writer) Write(p []byte) (int, error) { return w(p) }
