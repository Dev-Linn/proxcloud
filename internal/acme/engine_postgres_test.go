package acme

import (
	"context"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/cloud/dnsnames"
	"github.com/mutex-solutions/proxcloud/internal/durablejobs"
	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
)

const theirs = "somebody else's value"

func leafOf(t *testing.T, chain string) *x509.Certificate {
	t.Helper()
	b, _ := pem.Decode([]byte(chain))
	if b == nil {
		t.Fatal("no certificate")
	}
	c, err := x509.ParseCertificate(b.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// A domain and its wildcard are proved at one name with two values, beside what stands there. A renewal names the
// certificate it replaces, has a new key, and does not count at the authority. No row holds a key in the clear.
func TestIssueAndRenew(t *testing.T) {
	s := newSite(t, 0)
	s.dns.txt["_acme-challenge.example.org"] = []string{theirs}
	s.ask("p1", "c1", false, "*.Example.org.", "example.org")
	s.drain()
	first := s.certificate("c1")
	o := s.last("c1")
	if first.Generation != 1 || o.Result != Issued || o.FinalizingAt == nil || o.Exempt || o.NotAfter == nil {
		t.Fatalf("generation %d, row %+v", first.Generation, o)
	}
	if got := leafOf(t, first.Chain).DNSNames; !slices.Equal(slices.Sorted(slices.Values(got)), []string{"*.example.org", "example.org"}) {
		t.Fatalf("names %v", got)
	}
	if s.dns.most != 3 || !slices.Equal(s.dns.values("_acme-challenge.example.org"), []string{theirs}) || len(o.TXT) != 0 {
		t.Fatalf("at most %d values at the name, now %v, in the row %v", s.dns.most, s.dns.values("_acme-challenge.example.org"), o.TXT)
	}

	if again := s.ask("p1", "c1", true, "example.org", "*.example.org"); !again.Exempt || again.Replaces != o.ID {
		t.Fatalf("the renewal %+v", again)
	}
	s.drain()
	second := s.certificate("c1")
	if second.Generation != 2 || second.Key == first.Key || s.count(`SELECT count(*) FROM "acmeAccount"`) != 1 {
		t.Fatalf("generation %d, same key %v", second.Generation, second.Key == first.Key)
	}
	for _, table := range []string{orderTable, accountTable, "durable_job"} {
		if n := s.count(`SELECT count(*) FROM "` + table + `" x WHERE x::text LIKE '%PRIVATE KEY%'`); n != 0 {
			t.Fatalf("%d rows of %s hold a key", n, table)
		}
	}

	// An older database is restored: the authority has seen the replacement, the portal has not. The certificate that
	// is made then is counted.
	s.exec(`DELETE FROM "certificateOrder" WHERE (doc->>'baseGeneration')::int=1`)
	s.exec(`UPDATE "testCertificate" SET doc=doc||'{"generation":1}'`)
	if again := s.ask("p1", "c1", true, "example.org", "*.example.org"); !again.Exempt {
		t.Fatalf("%+v", again)
	}
	s.drain()
	rows := s.rows("c1")
	if len(rows) != 3 || rows[1].Result != Stopped || rows[1].FinalizingAt != nil || rows[2].Result != Issued || rows[2].Exempt || s.certificate("c1").Generation != 2 {
		t.Fatalf("after the restore: %+v", rows)
	}
}

// block stops the caller at its first call until release, and closes reached then.
type block struct {
	first           atomic.Bool
	reached, passed chan struct{}
}

func newBlock() *block { return &block{reached: make(chan struct{}), passed: make(chan struct{})} }
func (b *block) here() {
	if b.first.CompareAndSwap(false, true) {
		close(b.reached)
		<-b.passed
	}
}
func (b *block) wait(t *testing.T) {
	t.Helper()
	select {
	case <-b.reached:
	case <-time.After(30 * time.Second):
		t.Fatal("the run did not get there")
	}
}

// at makes a run stop at one of the points where something has been stored or is about to be.
func (s *site) at(point string) *block {
	b := newBlock()
	request := func(path string) func(http.ResponseWriter, *http.Request) bool {
		return func(_ http.ResponseWriter, r *http.Request) bool {
			if strings.HasPrefix(r.URL.Path, path) {
				b.here()
			}
			return false
		}
	}
	switch point {
	case "before the order":
		s.hook(request("/order-plz"), nil)
	case "after the TXT value":
		s.dns.set(func() { s.dns.added = func(string) { b.here() } })
	case "before finalizingAt":
		s.dns.set(func() { s.dns.removal = b.here })
	case "after finalizingAt":
		s.hook(request("/finalize-order/"), nil)
	case "before the store":
		s.hook(nil, func(r *http.Request) {
			if strings.HasPrefix(r.URL.Path, "/certZ/") {
				b.here()
			}
		})
	default:
		s.t.Fatal(point)
	}
	return b
}

// A run stops for good at each of the points; for the database that is a process that was killed. Another one takes the
// job. Later the first wakes up and goes on, as a machine that was frozen does. There is one new generation, the
// authority made no more certificates than the rows count, and no value of ours is left in the DNS.
func TestStopAtEveryPoint(t *testing.T) {
	for point, counted := range map[string]int{"before the order": 1, "after the TXT value": 1, "before finalizingAt": 1, "after finalizingAt": 2, "before the store": 2} {
		t.Run(point, func(t *testing.T) {
			s := newSite(t, 0)
			s.dns.txt["_acme-challenge.example.org"] = []string{theirs}
			b := s.at(point)
			s.ask("p1", "c1", false, "example.org", "*.example.org")
			frozen := make(chan error, 1)
			go func() { _, err := s.RunOnce(context.Background()); frozen <- err }()
			b.wait(t)
			s.exec(`UPDATE durable_job SET lease_until=clock_timestamp()-interval '1 second' WHERE state='running'`)
			s.drain()
			c := s.certificate("c1")
			if c.Generation != 1 {
				t.Fatalf("the second run left generation %d, rows %+v", c.Generation, s.rows("c1"))
			}
			if got := s.dns.values("_acme-challenge.example.org"); !slices.Equal(got, []string{theirs}) {
				t.Fatalf("the second run left values in the DNS: %v", got)
			}
			close(b.passed)
			if err := <-frozen; !errors.Is(err, durablejobs.ErrLeaseLost) {
				t.Fatalf("the frozen run ended with %v", err)
			}
			s.pass(landsFor)
			s.drain()

			if got := s.certificate("c1"); got != c || s.published.Load() != 1 {
				t.Fatalf("published %d times, generation %d", s.published.Load(), got.Generation)
			}
			rows := s.rows("c1")
			if len(rows) != 2 || rows[0].Result != Stopped || rows[1].Result != Issued {
				t.Fatalf("rows %+v", rows)
			}
			counts := 0
			for _, o := range rows {
				if o.FinalizingAt != nil {
					counts++
				}
				if len(o.TXT) != 0 {
					t.Errorf("values left in the row: %v", o.TXT)
				}
			}
			if made := int(s.finalized.Load()); counts != counted || made > counts {
				t.Fatalf("%d rows count, want %d; the authority made %d", counts, counted, made)
			}
			if got := s.dns.values("_acme-challenge.example.org"); !slices.Equal(got, []string{theirs}) {
				t.Fatalf("values left in the DNS: %v", got)
			}
			if n := s.count(`SELECT count(*) FROM durable_job WHERE state<>'succeeded'`); n != 0 {
				t.Fatalf("%d jobs are not done", n)
			}
		})
	}
}

// A run is frozen while it writes a TXT value, before the value is there. Another run ends the try and finds nothing to
// remove. Then the write lands after all, and the first run cannot remove it. The row still names the value, and it is
// removed when the write can no longer land.
func TestWriteThatLandsLate(t *testing.T) {
	const name = "_acme-challenge.example.org"
	s := newSite(t, 0)
	b := newBlock()
	s.dns.set(func() { s.dns.adding = b.here })
	first := s.ask("p1", "c1", false, "example.org")
	frozen := make(chan error, 1)
	go func() { _, err := s.RunOnce(context.Background()); frozen <- err }()
	b.wait(t)
	s.exec(`UPDATE durable_job SET lease_until=clock_timestamp()-interval '1 second' WHERE state='running'`)
	s.drain()
	if s.certificate("c1").Generation != 1 || len(s.dns.values(name)) != 0 {
		t.Fatalf("the second run: %+v, values %v", s.rows("c1"), s.dns.values(name))
	}
	s.dns.set(func() { s.dns.stuck = errors.New("no answer") })
	close(b.passed)
	if err := <-frozen; !errors.Is(err, durablejobs.ErrLeaseLost) {
		t.Fatalf("the frozen run ended with %v", err)
	}
	s.dns.set(func() { s.dns.stuck = nil })
	s.drain()
	if n := s.count(`SELECT count(*) FROM durable_job WHERE key=$1 AND state='pending' AND next_at>clock_timestamp()+interval '1 minute'`, first.ID); n != 1 || len(s.dns.values(name)) != 1 {
		t.Fatalf("%d jobs wait to remove %v", n, s.dns.values(name))
	}
	s.pass(landsFor)
	s.drain()
	if rows := s.rows("c1"); len(s.dns.values(name)) != 0 || len(rows[0].TXT) != 0 || s.count(`SELECT count(*) FROM durable_job WHERE state<>'succeeded'`) != 0 {
		t.Fatalf("left in the DNS: %v, rows %+v", s.dns.values(name), rows)
	}
}

// A write that was answered with an error may have been done all the same, or be done a moment later.
func TestWriteThatFailedIsRemovedTwice(t *testing.T) {
	const name = "_acme-challenge.example.org"
	s := newSite(t, 0)
	var limited atomic.Bool
	s.TXT = writerFunc{s.dns, func(ctx context.Context) error {
		end, ok := ctx.Deadline()
		limited.Store(ok && time.Until(end) <= addLimit)
		return context.DeadlineExceeded
	}}
	s.ask("p1", "c1", false, "example.org")
	s.drain()
	if o := s.rows("c1")[0]; !limited.Load() || o.Result != Failed || len(o.TXT) != 1 || o.TXT[0].Tries != 0 {
		t.Fatalf("a write with a deadline: %v, %+v", limited.Load(), o)
	}
	value := s.rows("c1")[0].TXT[0].Value
	s.dns.set(func() { s.dns.txt[name] = []string{value} })
	s.pass(landsFor)
	s.drain()
	if o := s.rows("c1")[0]; len(o.TXT) != 0 || len(s.dns.values(name)) != 0 {
		t.Fatalf("%+v, in the DNS %v", o, s.dns.values(name))
	}
}

// The authority gives the order of a stopped run back, so the next one has the same TXT value. Neither the stopped run, when
// it wakes up, nor the second removal of its value takes it away from the order that is at work.
func TestSameValueAgain(t *testing.T) {
	const name = "_acme-challenge.example.org"
	for next, certificate := range map[string]string{"the next try": "c1", "an order after a cancel": "c1", "another certificate": "c2"} {
		t.Run(next, func(t *testing.T) {
			s := newSite(t, 0)
			s.givesBack()
			run := func() chan error {
				ended := make(chan error, 1)
				go func() { _, err := s.RunOnce(context.Background()); ended <- err }()
				return ended
			}
			first, second := s.at("after the TXT value"), newBlock()
			old := s.ask("p1", "c1", false, "example.org")
			frozen := run()
			first.wait(t)
			if next != "the next try" {
				if err := s.Cancel(t.Context(), "c1"); err != nil {
					t.Fatal(err)
				}
			}
			s.exec(`UPDATE durable_job SET lease_until=clock_timestamp()-interval '1 second' WHERE state='running'`)
			if err := <-run(); err != nil || len(s.dns.values(name)) != 0 { // takes over, and removes for the first time
				t.Fatalf("%v, values %v", err, s.dns.values(name))
			}
			if next != "the next try" {
				s.ask("p1", certificate, false, "example.org")
			}
			s.dns.set(func() { s.dns.added = func(string) { second.here() } })
			ended := run()
			second.wait(t)

			close(first.passed)
			if err := <-frozen; !errors.Is(err, durablejobs.ErrLeaseLost) {
				t.Fatalf("the frozen run ended with %v", err)
			}
			if len(s.dns.values(name)) != 1 {
				t.Error("the frozen run took the value away")
			}
			s.pass(landsFor)
			s.drain()
			var o Order
			if _, err := s.orders().Get(t.Context(), old.ID, &o); err != nil || len(o.TXT) != 1 || len(s.dns.values(name)) != 1 {
				t.Errorf("%v: the second removal took the value away, or the old row forgot it: %v, %+v", err, s.dns.values(name), o)
			}
			close(second.passed)
			if err := <-ended; err != nil {
				t.Fatal(err)
			}
			if o := s.last(certificate); o.Result != Issued || s.finalized.Load() != 1 {
				t.Fatalf("%+v", o)
			}
			s.pass(landsFor)
			s.drain()
			if n := s.count(`SELECT count(*) FROM "certificateOrder" WHERE doc ? 'txt'`); n != 0 || len(s.dns.values(name)) != 0 {
				t.Fatalf("%d rows name a value, left %v", n, s.dns.values(name))
			}
			if n := s.count(`SELECT count(*) FROM durable_job WHERE state<>'succeeded'`); n != 0 {
				t.Fatalf("%d jobs are not done", n)
			}
		})
	}
}

// Two orders that are open together have one value: the first to end leaves it to the other one.
func TestSameValueTwice(t *testing.T) {
	const name = "_acme-challenge.example.org"
	s := newSite(t, 0)
	s.givesBack()
	b := s.at("after the TXT value")
	s.ask("p1", "c1", false, "example.org")
	ended := make(chan error, 1)
	go func() { _, err := s.RunOnce(context.Background()); ended <- err }()
	b.wait(t)
	s.ask("p1", "c2", false, "example.org")
	s.drain()
	if o := s.last("c2"); o.Result != Issued || len(o.TXT) != 1 || len(s.dns.values(name)) != 1 {
		t.Fatalf("in the DNS %v, %+v", s.dns.values(name), o)
	}
	close(b.passed)
	if err := <-ended; err != nil {
		t.Fatal(err)
	}
	s.pass(landsFor)
	s.drain()
	if n := s.count(`SELECT count(*) FROM "certificateOrder" WHERE doc ? 'txt'`); n != 0 || len(s.dns.values(name)) != 0 {
		t.Fatalf("%d rows name a value, left %v", n, s.dns.values(name))
	}
}

// A removal that is on its way takes a value away also when it is written meanwhile. The next try waits until it is done, or,
// when nobody will say so any more, until it can no longer take effect.
func TestRemovalOnItsWay(t *testing.T) {
	for _, done := range []bool{true, false} {
		t.Run(strconv.FormatBool(done), func(t *testing.T) {
			s := newSite(t, 0)
			s.givesBack()
			first, removal, asked, written := s.at("after the TXT value"), newBlock(), newBlock(), newBlock()
			close(asked.passed)
			s.ask("p1", "c1", false, "example.org")
			run := func() chan error {
				ended := make(chan error, 1)
				go func() { _, err := s.RunOnce(context.Background()); ended <- err }()
				return ended
			}
			frozen := run()
			first.wait(t)
			s.dns.set(func() { s.dns.removal, s.dns.added = removal.here, func(string) { written.here() } })
			s.exec(`UPDATE durable_job SET lease_until=clock_timestamp()-interval '1 second' WHERE state='running'`)
			old := run()
			removal.wait(t)
			s.mu.Lock()
			s.after = func(r *http.Request) {
				if strings.HasPrefix(r.URL.Path, "/authZ/") {
					asked.here()
				}
			}
			s.mu.Unlock()
			ended := run()
			asked.wait(t)
			select {
			case <-written.reached:
				t.Error("written while the same value was being removed")
			case <-time.After(1500 * time.Millisecond):
			}
			close(written.passed)
			began := time.Now()
			if done {
				close(removal.passed)
			} else {
				s.pass(removesFor)
			}
			if err := <-ended; err != nil {
				t.Fatal(err)
			}
			if o := s.last("c1"); o.Result != Issued || o.Try != 2 || time.Since(began) > removesFor/2 {
				t.Fatalf("after %v: %+v", time.Since(began), o)
			}
			if !done {
				close(removal.passed)
			}
			close(first.passed)
			if err := <-old; err != nil {
				t.Fatal(err)
			}
			if err := <-frozen; !errors.Is(err, durablejobs.ErrLeaseLost) {
				t.Fatal(err)
			}
		})
	}
}

// A fault of the portal itself is not said to be the authority's. The log has where a panic was and not what it said.
func TestFaultOfThePortal(t *testing.T) {
	for what, reason := range map[string]string{"panic": "panic", "txt": "database", "finalizingAt": "database"} {
		t.Run(what, func(t *testing.T) {
			s := newSite(t, 0)
			logs := logged(t)
			if what == "panic" {
				s.TXT = writerFunc{s.dns, func(context.Context) error { panic("secret words") }}
			} else {
				s.exec(`CREATE FUNCTION fault() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'secret words'; END $$`)
				s.exec(`CREATE TRIGGER fault BEFORE UPDATE ON "certificateOrder" FOR EACH ROW WHEN (NEW.doc ? '` + what + `') EXECUTE FUNCTION fault()`)
			}
			s.ask("p1", "c1", false, "example.org")
			s.drain()
			if o := s.last("c1"); o.Reason != reason || o.Failures != 1 || !strings.HasPrefix(o.Message, "The portal has a fault of its own") {
				t.Fatalf("%+v", o)
			}
			if l := logs(); !strings.Contains(l, "reason="+reason) || strings.Contains(l, "secret") || strings.Contains(l, "engine_postgres_test.go") != (what == "panic") {
				t.Fatal(l)
			}
		})
	}
}

// writerFunc is a TXT writer with another AddTXT.
type writerFunc struct {
	*testDNS
	add func(context.Context) error
}

func (w writerFunc) AddTXT(ctx context.Context, _, _, _, _ string) error { return w.add(ctx) }

// A run whose lease ran out does nothing that counts any more, also when nobody has taken the job yet.
func TestLeaseLost(t *testing.T) {
	for point, made := range map[string]int32{"before finalizingAt": 0, "before the store": 1} {
		t.Run(point, func(t *testing.T) {
			s := newSite(t, 0)
			b := s.at(point)
			s.ask("p1", "c1", false, "example.org")
			ended := make(chan error, 1)
			go func() { _, err := s.RunOnce(context.Background()); ended <- err }()
			b.wait(t)
			s.exec(`UPDATE durable_job SET lease_until=clock_timestamp()-interval '1 second'`)
			close(b.passed)
			if err := <-ended; !errors.Is(err, durablejobs.ErrLeaseLost) || s.finalized.Load() != made || s.published.Load() != 0 {
				t.Fatalf("%v, %d made, %d published", err, s.finalized.Load(), s.published.Load())
			}
			s.drain()
			if s.finalized.Load() != made+1 || s.published.Load() != 1 {
				t.Fatalf("then %d made, %d published", s.finalized.Load(), s.published.Load())
			}
		})
	}
}

// A stop of the process, as at an upgrade, costs no certificate: before the order is finalized the try ends and the next one
// can start at once; after that it is finished first.
func TestStopOfTheProcess(t *testing.T) {
	for _, c := range []struct {
		point string
		want  []string
	}{{"after the TXT value", []string{Stopped, ""}}, {"before finalizingAt", []string{Stopped, ""}}, {"after finalizingAt", []string{Issued}}, {"before the store", []string{Issued}}} {
		t.Run(c.point, func(t *testing.T) {
			s := newSite(t, 0)
			b := s.at(c.point)
			s.ask("p1", "c1", false, "example.org")
			ctx, stop := context.WithCancel(context.Background())
			ended := make(chan struct{})
			go func() { defer close(ended); s.Run(ctx) }()
			b.wait(t)
			stop()
			close(b.passed)
			<-ended
			var got []string
			for _, o := range s.rows("c1") {
				got = append(got, o.Result)
			}
			if !slices.Equal(got, c.want) {
				t.Fatalf("results %q, want %q", got, c.want)
			}
			if v := s.dns.values("_acme-challenge.example.org"); len(v) != 0 {
				t.Fatalf("values left: %v", v)
			}
			s.exec(`UPDATE durable_job SET next_at=clock_timestamp() WHERE state='pending'`)
			s.drain() // the next process, at once: no lease has to run out
			if s.certificate("c1").Generation != 1 || s.finalized.Load() != 1 {
				t.Fatalf("generation %d after %d certificates", s.certificate("c1").Generation, s.finalized.Load())
			}
		})
	}
}

// Cancel, or an ask for other names, ends the open order: nothing is finalized any more, and nothing of a finished one is
// published.
func TestCancel(t *testing.T) {
	for point, made := range map[string]int32{"before finalizingAt": 0, "before the store": 1} {
		t.Run(point, func(t *testing.T) {
			s := newSite(t, 0)
			b := s.at(point)
			first := s.ask("p1", "c1", false, "example.org")
			if same := s.ask("p1", "c1", false, "EXAMPLE.org"); same.ID != first.ID {
				t.Fatal("a second ask for the same made another order")
			}
			ended := make(chan error, 1)
			go func() { _, err := s.RunOnce(context.Background()); ended <- err }()
			b.wait(t)
			if err := s.Cancel(t.Context(), "c1"); err != nil {
				t.Fatal(err)
			}
			close(b.passed)
			if err := <-ended; err != nil {
				t.Fatal(err)
			}
			if s.published.Load() != 0 || s.finalized.Load() != made || s.last("c1").Result != Cancelled || len(s.dns.values("_acme-challenge.example.org")) != 0 {
				t.Fatalf("published %d, made %d, row %+v", s.published.Load(), s.finalized.Load(), s.last("c1"))
			}
			s.ask("p1", "c1", false, "example.org")
			other := s.ask("p1", "c1", false, "example.org", "www.example.org")
			s.drain()
			if rows := s.rows("c1"); len(rows) != 3 || rows[1].Result != Cancelled || rows[2].ID != other.ID || rows[2].Result != Issued {
				t.Fatalf("rows %+v", rows)
			}
		})
	}
}

// Content that came in between is not overwritten.
func TestSuperseded(t *testing.T) {
	s := newSite(t, 0)
	b := s.at("before the store")
	s.ask("p1", "c1", false, "example.org")
	ended := make(chan error, 1)
	go func() { _, err := s.RunOnce(context.Background()); ended <- err }()
	b.wait(t)
	s.exec(`UPDATE "testCertificate" SET doc=doc||'{"generation":1,"chain":"uploaded"}'`)
	close(b.passed)
	if err := <-ended; err != nil {
		t.Fatal(err)
	}
	if o := s.last("c1"); s.certificate("c1").Chain != "uploaded" || o.Result != Superseded || o.Chain == "" {
		t.Fatalf("%+v", o)
	}
}

// Two orders ask at the same moment for the last place of a domain's week, of two projects that know nothing of each other:
// one starts, the other waits with a date. 40 rounds, since it is a race.
func TestBudgetAtTheEdge(t *testing.T) {
	s := newSite(t, 0)
	s.spentRows("example.org", ages(perDomain-DefaultReserve-1, 24*time.Hour)...)
	for round := range 40 {
		var wg sync.WaitGroup
		s.ask("p1", "a", false, "a.example.org")
		s.ask("p2", "b", false, "b.example.org")
		start := make(chan struct{})
		for range 2 {
			j, err := s.Jobs.ClaimKinds(t.Context(), time.Minute, []string{durablejobs.CertificateIssue})
			if err != nil || j == nil {
				t.Fatal(j, err)
			}
			var o Order
			if _, err := s.orders().Get(t.Context(), j.Key, &o); err != nil {
				t.Fatal(err)
			}
			wg.Go(func() {
				<-start
				if _, _, err := s.begin(t.Context(), j, &o); err != nil {
					t.Error(err)
				}
			})
		}
		close(start)
		wg.Wait()
		started, waits := 0, 0
		for _, o := range []Order{s.last("a"), s.last("b")} {
			switch {
			case o.StartedAt != nil:
				started++
			case o.Reason == reasonDomain && o.NextTryAt != nil && strings.Contains(o.Message, "example.org"):
				waits++
			}
		}
		if started != 1 || waits != 1 {
			t.Fatalf("round %d: %d started, %d wait", round, started, waits)
		}
		s.exec(`DELETE FROM "certificateOrder" WHERE doc->>'certificateId' IN ('a','b')`)
		s.exec(`DELETE FROM durable_job`)
	}
}

// An order that does not fit waits with the date at which a place is free, and gets it then, before one that came later. A
// renewal in the authority's window does not wait.
func TestQueueGetsItsTurn(t *testing.T) {
	s := newSite(t, 0)
	s.ask("p1", "renewed", false, "renewed.example.org")
	s.drain()
	s.spentRows("example.org", append(ages(perDomain-DefaultReserve-1, time.Hour), 5*24*time.Hour)...)
	first := s.ask("p1", "first", false, "first.example.org")
	s.drain()
	first2 := s.last("first")
	if wait := time.Until(*first2.NextTryAt); first2.ID != first.ID || first2.Reason != reasonDomain || wait < 47*time.Hour || wait > 7*24*time.Hour {
		t.Fatalf("%+v waits %v", first2, wait)
	}
	s.ask("p1", "renewed", true, "renewed.example.org")
	s.drain()
	if s.certificate("renewed").Generation != 2 {
		t.Fatalf("a renewal waits: %+v", s.last("renewed"))
	}
	s.pass(50 * time.Hour) // one of the two places over the limit is free
	s.exec(`DELETE FROM "certificateOrder" WHERE doc->>'certificateId'='renewed'`)
	s.asleep(first)
	s.ask("p2", "second", false, "second.example.org")
	s.drain()
	if o := s.last("second"); o.StartedAt != nil || o.Reason != reasonDomain {
		t.Fatalf("the later one was first: %+v", o)
	}
	s.awake(first)
	s.drain()
	if s.certificate("first").Generation != 1 || s.certificate("second").Generation != 0 {
		t.Fatalf("first %+v, second %+v", s.last("first"), s.last("second"))
	}
}

// The fourth order for the same names in 7 days waits, whichever certificate or project asks.
func TestSameNames(t *testing.T) {
	s := newSite(t, 0)
	for _, c := range []string{"c1", "c2", "c3", "c4"} {
		s.ask("project-of-"+c, c, false, "example.org")
	}
	s.drain()
	if o := s.last("c4"); s.published.Load() != 3 || o.Reason != reasonNames || o.StartedAt != nil {
		t.Fatalf("%d published, the fourth %+v", s.published.Load(), o)
	}
	// One place is free, and a later order looks first: it stands behind.
	fourth := s.last("c4")
	s.exec(`UPDATE "certificateOrder" SET doc=doc||jsonb_build_object('finalizingAt', clock_timestamp()-interval '8 days') WHERE doc->>'certificateId'='c1'`)
	s.asleep(&fourth)
	s.ask("project-of-c5", "c5", false, "example.org")
	s.drain()
	if o := s.last("c5"); o.StartedAt != nil || o.Reason != reasonNames {
		t.Fatalf("the later one was first: %+v", o)
	}
	s.awake(&fourth)
	s.drain()
	if s.certificate("c4").Generation != 1 || s.certificate("c5").Generation != 0 {
		t.Fatalf("the fourth %+v, the fifth %+v", s.last("c4"), s.last("c5"))
	}
	s.pass(week)
	s.drain()
	if s.published.Load() != 5 {
		t.Fatalf("after a week: %+v", s.last("c5"))
	}
}

// The site has the reserve for itself, however many projects wait for the domain. When it is used too, the site waits.
func TestReserveIsTheSites(t *testing.T) {
	s := newSite(t, 0)
	s.spentRows("example.org", ages(perDomain-DefaultReserve, time.Hour)...)
	for i := range 10 {
		n := strconv.Itoa(i)
		s.ask("p"+n, "waits"+n, false, "waits"+n+".example.org")
	}
	s.drain()
	s.ask(dnsnames.Site, "site", false, "portal.example.org")
	s.drain()
	if o := s.last("site"); s.published.Load() != 1 || o.Result != Issued {
		t.Fatalf("%d published, the site %+v", s.published.Load(), o)
	}
	s.spentRows("example.org", ages(DefaultReserve-1, time.Hour)...)
	s.ask(dnsnames.Site, "site2", false, "console.example.org")
	s.drain()
	if o := s.last("site2"); o.StartedAt != nil || o.Reason != reasonDomain || o.FullDomain != "example.org" {
		t.Fatalf("the 51st: %+v", o)
	}
}

// What the database gives to decide: an owner's orders for whatever domain, and nothing of another authority.
func TestWhatIsCounted(t *testing.T) {
	s := newSite(t, 0)
	for i := range perDay {
		n := strconv.Itoa(i)
		s.spentRow("p2", "another", "example.org", "example.org", time.Hour)
		s.spentRow("p1", testAuthority, "n"+n+".example"+n+".net", "example"+n+".net", 2*time.Hour)
	}
	s.ask("p2", "c2", false, "example.org")
	s.ask("p1", "c1", false, "example.org")
	s.drain()
	if o := s.last("c2"); o.Result != Issued {
		t.Fatalf("held by the certificates of another authority: %+v", o)
	}
	if o := s.last("c1"); o.StartedAt != nil || o.Reason != reasonDay {
		t.Fatalf("the 21st of an owner in a day: %+v", o)
	}
}

// A failure is a fixed sentence and a wait that doubles. A limit of the authority is no failure and lasts as long as it says.
func TestFailuresAndLimits(t *testing.T) {
	s := newSite(t, 0)
	logs := logged(t)
	near := func(o Order, want time.Duration) {
		t.Helper()
		if o.NextTryAt == nil || time.Until(*o.NextTryAt) < want-time.Minute || time.Until(*o.NextTryAt) > want+time.Minute {
			t.Fatalf("next try %v, want in %v", o.NextTryAt, want)
		}
	}
	s.dns.set(func() { s.dns.lie = true })
	s.ask("p1", "c1", false, "shop.example.org")
	s.drain()
	o := s.last("c1")
	if o.Failures != 1 || o.Reason != "not_proved" || o.Message != "The authority did not find the proof in the DNS of shop.example.org" {
		t.Fatalf("%+v", o)
	}
	near(o, time.Hour)
	s.exec(`UPDATE durable_job SET next_at=clock_timestamp() WHERE state='pending'`)
	s.drain()
	if len(s.rows("c1")) != 2 {
		t.Fatal("tried again too early")
	}

	s.dns.set(func() { s.dns.lie, s.dns.refuse["p1"] = false, errors.New("secret words of a provider") })
	s.pass(time.Hour)
	s.drain()
	o = s.last("c1")
	if o.Failures != 2 || o.Reason != "dns_write" || strings.Contains(o.Message, "secret") {
		t.Fatalf("%+v", o)
	}
	near(o, 2*time.Hour)

	s.dns.set(func() { delete(s.dns.refuse, "p1") })
	s.hook(func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != "/order-plz" {
			return false
		}
		w.Header().Set("Content-Type", "application/problem+json")
		w.Header().Set("Retry-After", "18000")
		w.WriteHeader(http.StatusTooManyRequests)
		_ = json.NewEncoder(w).Encode(map[string]any{"type": "urn:ietf:params:acme:error:rateLimited", "detail": "secret words", "status": 429})
		return true
	}, nil)
	s.pass(2 * time.Hour)
	s.drain()
	o = s.last("c1")
	if o.Failures != 2 || o.Reason != reasonLimit || strings.Contains(o.Message, "secret") || s.rows("c1")[2].Result != Limited {
		t.Fatalf("%+v", o)
	}
	near(o, 5*time.Hour)

	s.hook(nil, nil)
	var once atomic.Bool
	s.Publish = func(tc context.Context, o *Order, chain, key string) error {
		if once.CompareAndSwap(false, true) {
			return errors.New("secret words of a database")
		}
		return s.publishTest(tc, o, chain, key)
	}
	s.pass(5 * time.Hour)
	s.drain()
	if s.certificate("c1").Generation != 1 {
		t.Fatalf("%+v", s.last("c1"))
	}

	// The words of others are neither in the log nor in the database; the reason and the authority's status are in the log.
	for _, want := range []string{"reason=not_proved", "reason=dns_write", "reason=authority_limit status=429", "is not removed yet", "is not stored yet"} {
		if !strings.Contains(logs(), want) {
			t.Errorf("not logged: %s", want)
		}
	}
	for _, table := range []string{orderTable, accountTable, "durable_job"} {
		if n := s.count(`SELECT count(*) FROM "` + table + `" x WHERE x::text LIKE '%secret%'`); n != 0 || strings.Contains(logs(), "secret") {
			t.Fatalf("%d rows of %s, or the log:\n%s", n, table, logs())
		}
	}
}

// An authority that makes no account now is waited for in place: no try has started.
func TestNoAccountYet(t *testing.T) {
	s := newSite(t, 0)
	logs := logged(t)
	s.hook(func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != "/sign-me-up" {
			return false
		}
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"type":"urn:ietf:params:acme:error:rateLimited","detail":"secret words","status":429}`))
		return true
	}, nil)
	s.ask("p1", "c1", false, "example.org")
	s.drain()
	if o := s.last("c1"); len(s.rows("c1")) != 1 || o.StartedAt != nil || o.Reason != reasonLimit || o.Failures != 0 || o.NextTryAt == nil {
		t.Fatalf("%+v", o)
	}
	if !strings.Contains(logs(), "reason=authority_limit status=429") || strings.Contains(logs(), "secret") {
		t.Fatal(logs())
	}
	s.hook(nil, nil)
	s.pass(limitedFor)
	s.drain()
	if s.certificate("c1").Generation != 1 || s.count(`SELECT count(*) FROM "acmeAccount"`) != 1 {
		t.Fatalf("%+v", s.last("c1"))
	}

	// The authority has moved: what its old address said about the account is not used at the new one.
	s.exec(`UPDATE "acmeAccount" SET doc=doc||'{"directory":"https://old.test/dir","url":"https://old.test/account/1"}'`)
	s.ask("p1", "c2", false, "example.net")
	s.drain()
	if rows := s.rows("c2"); len(rows) != 1 || rows[0].Result != Issued {
		t.Fatalf("%+v", rows)
	}
}

func TestBackoff(t *testing.T) {
	for failures, want := range []int{1, 2, 4, 8, 16, 24, 24, 24} {
		if got := failure(&Order{Failures: failures}, "", "").delay; got != time.Duration(want)*time.Hour {
			t.Errorf("after %d failures %v, want %dh", failures, got, want)
		}
	}
}

// CAA records that shut the authority out are said before an order is made, with the line to add. The order goes on by
// itself when it is there.
func TestCAAHoldsTheOrder(t *testing.T) {
	s := newSite(t, 0)
	s.dns.set(func() { s.dns.caa["example.org"] = []string{"issue other.test", "issuewild ;"} })
	s.ask("p1", "c1", false, "shop.example.org", "*.api.example.org")
	s.drain()
	var acct accountRow
	if _, err := s.DB.C(accountTable).Get(t.Context(), accountID("p1", testAuthority), &acct); err != nil {
		t.Fatal(err)
	}
	line := func(tag string) string {
		return `example.org CAA 0 ` + tag + ` "ca.test; accounturi=` + acct.URL + `"`
	}
	o := s.last("c1")
	if o.Reason != reasonCAA || o.StartedAt != nil || !slices.Equal(o.Records, []string{line("issuewild"), line("issue")}) {
		t.Fatalf("%+v", o)
	}
	if wait := time.Until(*o.NextTryAt); wait < 4*time.Minute || wait > 5*time.Minute {
		t.Fatalf("the records are looked at again in %v", wait)
	}
	s.dns.set(func() {
		s.dns.caa["example.org"] = append(s.dns.caa["example.org"], "issue ca.test; accounturi="+acct.URL, "issuewild ca.test; accounturi="+acct.URL)
	})
	s.pass(caaAgain)
	s.drain()
	if o := s.last("c1"); o.ID == "" || o.Result != Issued || len(o.Records) != 0 {
		t.Fatalf("%+v", o)
	}
}

// The line to add names the end of an alias, where the record stands: beside a CNAME there can be none. A name whose records
// cannot be read decides nothing, and hides nothing about the others.
func TestCAALines(t *testing.T) {
	dns := newTestDNS(t)
	dns.alias["shop.example.org"] = "shop.example.net"
	dns.alias["plain.example.org"] = "plain.example.net" // the target has no record: the rules of example.org stand
	dns.caa["shop.example.net"] = []string{"issue other.test"}
	dns.caa["example.org"] = []string{"issue ca.test"}
	dns.caa["example.com"] = []string{"issue ;"}
	dns.broken["a.example.com"], dns.broken["z.example.com"] = true, true
	e := &Engine{Resolvers: []string{dns.addr}}
	line := func(at string) string { return at + ` CAA 0 issue "ca.test; accounturi=me"` }
	for _, c := range []struct{ names, want []string }{
		{[]string{"shop.example.org", "plain.example.org"}, []string{line("shop.example.net")}},
		{[]string{"a.example.com", "shop.example.com"}, []string{line("example.com")}},
		{[]string{"shop.example.com", "z.example.com"}, []string{line("example.com")}},
		{[]string{"a.example.com", "shop.example.com", "z.example.com", "shop.example.org"}, []string{line("example.com"), line("shop.example.net")}},
		{[]string{"a.example.com"}, nil},
	} {
		if got := e.caaMissing(t.Context(), []string{"ca.test"}, "me", c.names); !slices.Equal(got, c.want) {
			t.Errorf("%v: %q, want %q", c.names, got, c.want)
		}
	}
}

// The authority skips the challenge for a name the same account proved before. So every project has its own: a project
// without the DNS gets no certificate for a name another one just proved.
func TestAccountPerProject(t *testing.T) {
	s := newSite(t, 100)
	s.dns.refuse["p2"] = errors.New("not your zone")
	s.ask("p1", "c1", false, "example.org")
	s.drain()
	s.ask("p1", "c2", false, "example.org") // the control: the same account needs no proof any more
	s.dns.set(func() { s.dns.refuse["p1"] = errors.New("withdrawn") })
	s.drain()
	s.ask("p2", "c3", false, "example.org")
	s.drain()
	if s.certificate("c1").Generation != 1 || s.certificate("c2").Generation != 1 || s.certificate("c3").Generation != 0 {
		t.Fatalf("c2 %+v, c3 %+v", s.last("c2"), s.last("c3"))
	}

	// The key of one project's account does not open in the row of another.
	s.exec(`UPDATE "acmeAccount" SET doc=doc||jsonb_build_object('sealed', (SELECT doc->>'sealed' FROM "acmeAccount" WHERE doc->>'projectId'='p1')) WHERE doc->>'projectId'='p2'`)
	s.ask("p2", "c4", false, "example.org")
	s.drain()
	if o := s.last("c4"); o.StartedAt != nil || o.Reason != "no_portal_key" {
		t.Fatalf("%+v", o)
	}
}

// Free of the limits is only the first try to renew a generation, in the window the authority gives. A certificate that
// ended, or that somebody uploaded, is not renewed but made new.
func TestExempt(t *testing.T) {
	s := newSite(t, 0)
	s.ask("p1", "c1", false, "example.org")
	s.drain()
	made := s.last("c1").ID
	look := func(what string, window bool, replaces string, exempt bool) *Order {
		t.Helper()
		if err := s.Cancel(t.Context(), "c1"); err != nil {
			t.Fatal(err)
		}
		o := s.ask("p1", "c1", window, "example.org")
		if o.Replaces != replaces || o.Exempt != exempt {
			t.Errorf("%s: replaces %q, exempt %v", what, o.Replaces, o.Exempt)
		}
		return o
	}
	look("outside the window", false, made, false)
	o := look("in the window", true, made, true)
	s.exec(`UPDATE "certificateOrder" SET doc=doc||jsonb_build_object('startedAt', clock_timestamp()) WHERE id=$1`, o.ID)
	look("after a try", true, made, false)
	s.exec(`DELETE FROM "certificateOrder" WHERE id<>$1`, made)
	s.exec(`UPDATE "certificateOrder" SET doc=doc||'{"notAfter":"2026-01-01T00:00:00Z"}'`)
	look("ended", true, "", false)
	s.exec(`UPDATE "testCertificate" SET doc=doc||'{"generation":2}'`)
	look("after an upload", true, "", false)
}

// A renewal that waited until it is none any more is counted like a new certificate: when it starts, the window has to be open
// and the certificate it replaces has to be there and not ended.
func TestExemptEndsWhileWaiting(t *testing.T) {
	for what, c := range map[string]struct {
		change   string // after the window's time, if ""
		replaces bool
	}{
		"the window is over":        {"", true},
		"the certificate has ended": {`UPDATE "certificateOrder" SET doc=doc||jsonb_build_object('notAfter', clock_timestamp()) WHERE doc->>'result'='ISSUED'`, false},
		"its row is gone":           {`DELETE FROM "certificateOrder" WHERE doc->>'result'='ISSUED'`, false},
		"it cannot be read":         {`UPDATE "certificateOrder" SET doc=doc||'{"chain":"nothing"}' WHERE doc->>'result'='ISSUED'`, false},
	} {
		t.Run(what, func(t *testing.T) {
			s := newSite(t, 0)
			s.ask("p1", "c1", false, "example.org")
			s.drain()
			s.dns.set(func() { s.dns.caa["example.org"] = []string{"issue other.test"} })
			if o := s.ask("p1", "c1", true, "example.org"); !o.Exempt {
				t.Fatalf("%+v", o)
			}
			s.drain()
			if o := s.last("c1"); o.Reason != reasonCAA || !o.Exempt {
				t.Fatalf("%+v", o)
			}
			if c.change == "" {
				s.pass(testWindow)
			} else {
				s.exec(c.change)
				s.pass(caaAgain)
			}
			s.dns.set(func() { delete(s.dns.caa, "example.org") })
			s.spentRows("example.org", ages(perDomain-DefaultReserve, time.Hour)...)
			s.drain()
			if o := s.last("c1"); o.Exempt || o.StartedAt != nil || o.Reason != reasonDomain || (o.Replaces != "") != c.replaces {
				t.Fatalf("%+v", o)
			}
			s.pass(week)
			s.drain()
			if o := s.last("c1"); s.certificate("c1").Generation != 2 || o.Exempt {
				t.Fatalf("%+v", o)
			}
		})
	}
}

// A test authority that began anew knows neither the account nor the old certificate. The second try repairs both.
func TestAuthorityThatForgot(t *testing.T) {
	s := newSite(t, 0)
	s.ask("p1", "c1", false, "example.org")
	s.drain()
	fresh, _ := pebble(s.dns.addr, 0)
	s.mu.Lock()
	s.ca = fresh
	s.mu.Unlock()
	s.ask("p1", "c1", true, "example.org")
	s.drain()
	s.pass(time.Hour)
	s.drain()
	if rows := s.rows("c1"); s.certificate("c1").Generation != 2 || len(rows) != 3 || rows[1].Result != Failed {
		t.Fatalf("%+v", rows)
	}
}

// Content that does not fit is not published: here a certificate of an authority nobody trusts, asked for as a public one.
func TestContentIsChecked(t *testing.T) {
	s := newSite(t, 0)
	trusted := s.publicRoots
	s.Authorities[0].Public, s.publicRoots = true, x509.NewCertPool()
	s.ask("p1", "c1", false, "example.org")
	s.drain()
	if rows := s.rows("c1"); s.published.Load() != 0 || rows[0].Result != Failed || rows[0].FinalizingAt == nil || rows[1].Reason != "bad_certificate" {
		t.Fatalf("%+v", rows)
	}
	s.publicRoots = trusted
	s.pass(time.Hour)
	s.drain()
	c := s.certificate("c1")
	if c.Generation != 1 {
		t.Fatalf("%+v", s.last("c1"))
	}
	_, other, err := newKey(KeyECDSA)
	if err != nil {
		t.Fatal(err)
	}
	// made is a certificate with its key, made here.
	made := func(from, until time.Duration, authority bool) (chain, keyPEM string) {
		t.Helper()
		key, keyPEM, err := newKey(KeyECDSA)
		if err != nil {
			t.Fatal(err)
		}
		tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), DNSNames: []string{"example.org"}, NotBefore: time.Now().Add(from), NotAfter: time.Now().Add(until),
			BasicConstraintsValid: true, IsCA: authority}
		der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, key.Public(), key)
		if err != nil {
			t.Fatal(err)
		}
		return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})), keyPEM
	}
	for _, c := range []struct {
		from, until time.Duration
		authority   bool
		want        string
	}{{-time.Hour, time.Hour, false, ""}, {-2 * time.Hour, -time.Hour, false, "it is not valid now"}, {time.Hour, 2 * time.Hour, false, "it is not valid now"},
		{-time.Hour, time.Hour, true, "it is an authority's own"}} {
		chain, key := made(c.from, c.until, c.authority)
		if err := s.check(&Authority{}, []string{"example.org"}, chain, key); (err == nil) != (c.want == "") || err != nil && err.Error() != c.want {
			t.Errorf("%+v: %v", c, err)
		}
	}
	auth := &Authority{}
	if s.check(auth, []string{"example.org"}, c.Chain, c.Key) != nil || s.check(auth, []string{"example.org"}, c.Chain, other) == nil ||
		s.check(auth, []string{"example.org", "www.example.org"}, c.Chain, c.Key) == nil {
		t.Fatal("the check of a certificate")
	}
}

// A value that cannot be removed does not hold up the certificate. It is tried five times and then named in the row.
func TestValueThatStays(t *testing.T) {
	s := newSite(t, 0)
	s.dns.set(func() { s.dns.stuck = errors.New("no answer") })
	s.ask("p1", "c1", false, "example.org")
	s.ask("p1", "c2", false, "example.net")
	s.drain()
	if s.published.Load() != 2 || s.last("c1").TXT[0].Tries != 1 {
		t.Fatalf("%+v", s.last("c1"))
	}
	for n := range 4 {
		if n == 3 {
			s.exec(`UPDATE durable_job SET next_at=clock_timestamp()+interval '1 day' WHERE key=$1`, s.last("c2").ID)
		}
		s.pass(time.Hour)
		s.drain()
	}
	if o := s.last("c1"); len(o.TXT) != 1 || o.TXT[0].Tries != cleanTries || s.count(`SELECT count(*) FROM durable_job WHERE key=$1 AND state='succeeded'`, o.ID) != 1 {
		t.Fatalf("%+v", o)
	}
	s.dns.set(func() { s.dns.stuck = nil })
	s.pass(24 * time.Hour)
	s.drain()
	if o := s.last("c2"); len(o.TXT) != 0 || len(s.dns.values("_acme-challenge.example.net")) != 0 {
		t.Fatalf("%+v", o)
	}
}

// Resolvers that never show the value, or do not answer at all, only cost time.
func TestResolversThatDoNotHelp(t *testing.T) {
	s := newSite(t, 0)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closed := l.Addr().String()
	_ = l.Close()
	s.Resolvers = []string{closed, newTestDNS(t).addr}
	s.ask("p1", "c1", false, "example.org")
	began := time.Now()
	s.drain()
	if s.certificate("c1").Generation != 1 || time.Since(began) < txtWait {
		t.Fatalf("after %v: %+v", time.Since(began), s.last("c1"))
	}

	// None answers, as where the portal may not ask them: the authority looks itself.
	s.Resolvers = []string{closed}
	s.dns.set(func() { s.dns.caa["example.net"] = []string{"issue ca.test"} })
	s.ask("p1", "c2", false, "example.net")
	s.drain()
	if s.certificate("c2").Generation != 1 {
		t.Fatalf("%+v", s.last("c2"))
	}
}

// A job whose runs stopped too often is started over: nothing else would look at the certificate again. Rows go 30 days
// after the end of the certificate, and while a job still needs one it stays.
func TestSweep(t *testing.T) {
	s := newSite(t, 0)
	s.ask("p1", "c1", false, "example.org")
	s.exec(`UPDATE durable_job SET state='dead',attempts=max_attempts,last_error='lease_expired',finished_at=clock_timestamp()`)
	s.drain()
	if s.published.Load() != 0 {
		t.Fatal("a dead job ran")
	}
	if err := s.Sweep(t.Context()); err != nil {
		t.Fatal(err)
	}
	s.drain()
	if s.published.Load() != 1 {
		t.Fatalf("%+v", s.last("c1"))
	}
	// A try that made no certificate counts for the limits, so its row stays for 30 days too.
	s.ask("p1", "c2", false, "example.net")
	if err := s.Cancel(t.Context(), "c2"); err != nil {
		t.Fatal(err)
	}
	s.drain()
	for _, c := range []struct {
		days time.Duration
		rows int
	}{{29, 1}, {2, 0}} {
		s.pass(c.days * 24 * time.Hour)
		if err := s.Sweep(t.Context()); err != nil {
			t.Fatal(err)
		}
		if n := len(s.rows("c2")); n != c.rows {
			t.Fatalf("%d more days: %d rows without a certificate", c.days, n)
		}
	}
	month := 31 * 24 * time.Hour
	s.pass(month)
	left := func() int {
		t.Helper()
		if err := s.Sweep(t.Context()); err != nil {
			t.Fatal(err)
		}
		return len(s.rows("c1"))
	}
	if left() != 1 {
		t.Fatal("the row went before its certificate ended")
	}
	end := time.Now().Add(-month)
	if _, err := s.orders().SetFields(t.Context(), nil, pgdoc.M{"notAfter": end}, nil); err != nil {
		t.Fatal(err)
	}
	s.exec(`UPDATE durable_job SET state='pending',finished_at=NULL`)
	if left() != 1 {
		t.Fatal("the row went before its job")
	}
	s.exec(`UPDATE durable_job SET state='succeeded',finished_at=clock_timestamp()`)
	if left() != 0 {
		t.Fatal("the row stays for ever")
	}
}

// Start is part of the caller's transaction.
func TestStartRollsBack(t *testing.T) {
	s := newSite(t, 0)
	no := errors.New("no")
	err := s.DB.WithTx(t.Context(), func(tc context.Context) error {
		if _, err := s.Start(tc, Ask{CertificateID: "c1", Owner: "p1", Authority: testAuthority, Names: []string{"example.org"}}); err != nil {
			return err
		}
		return no
	})
	if !errors.Is(err, no) || s.count(`SELECT count(*) FROM durable_job`) != 0 || len(s.rows("c1")) != 0 {
		t.Fatal(err)
	}
	for _, ask := range []Ask{{CertificateID: "c1", Owner: "p1", Authority: "unknown"}, {CertificateID: "c1", Owner: "p1", Authority: testAuthority, KeyType: "dsa"},
		{Owner: "p1", Authority: testAuthority}, {CertificateID: "c1", Authority: testAuthority}} {
		ask.Names = []string{"example.org"}
		if _, err := s.Start(t.Context(), ask); err == nil {
			t.Errorf("%+v was taken", ask)
		}
	}
}
