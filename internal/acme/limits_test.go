package acme

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	proto "github.com/mholt/acmez/v3/acme"

	"github.com/mutex-solutions/proxcloud/internal/cloud/dnsnames"
)

func TestDecide(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	ago := func(d time.Duration) *time.Time { at := now.Add(-d); return &at }
	const day = 24 * time.Hour
	// made are n certificates of an owner for names of their own, made an hour apart, the oldest `oldest` ago.
	made := func(n int, owner, domain string, oldest time.Duration, change ...func(*Order)) (rows []Order) {
		for i := range n {
			at := ago(oldest - time.Duration(i)*time.Hour)
			o := Order{ID: fmt.Sprint(owner, i), Owner: owner, Names: []string{fmt.Sprintf("%s-%d.%s", owner, i, domain)}, Domains: []string{"example.net"},
				Try: 2, StartedAt: at, FinalizingAt: at, Result: Issued}
			for _, c := range change {
				c(&o)
			}
			rows = append(rows, o)
		}
		return rows
	}
	named := func(o *Order) { o.Names = []string{"shop.apps.example.net"} }
	exempt := func(o *Order) { o.Exempt = true }
	noCertificate := func(o *Order) { o.FinalizingAt, o.Result = nil, Failed }
	onTheWay := func(o *Order) { o.FinalizingAt, o.Result = nil, "" }
	asked := func(o *Order) { o.Try, o.FinalizingAt, o.Result = 1, nil, Failed }
	waiting := func(o *Order) {
		o.StartedAt, o.FinalizingAt, o.Result, o.Reason, o.FullDomain, o.CreatedAt = nil, nil, "", reasonDomain, "example.net", *ago(time.Hour)
	}
	because := func(reason string) func(*Order) {
		return func(o *Order) { waiting(o); o.Try, o.Reason, o.FullDomain = 1, reason, "" }
	}
	forCom := func(o *Order) { o.Domains, o.FullDomain = []string{"example.com", "example.net"}, "example.com" }
	newer := func(o *Order) { o.CreatedAt = now.Add(time.Hour) }
	forNames := func(o *Order) { o.Reason = reasonNames }
	apps := Site{Zones: []string{"apps.example.net"}}
	other := func(o *Order) { o.Names, o.Domains = []string{"www.example.com"}, []string{"example.com"} }

	for name, c := range map[string]struct {
		rows    []Order
		site    Site
		owner   string
		exempt  bool
		try     int
		name    string // of the order, shop.apps.example.net if ""
		reason  string
		in      time.Duration
		message string
	}{
		"nothing made yet":                         {},
		"three for these names":                    {rows: made(3, "x", "example.net", 3*day, named), reason: reasonNames, in: 4 * day},
		"three, one of them free":                  {rows: append(made(2, "x", "example.net", 3*day, named), made(1, "y", "", day, named, exempt)...)},
		"three, one without a certificate":         {rows: append(made(2, "x", "example.net", 3*day, named), made(1, "y", "", day, named, noCertificate)...)},
		"three, one on its way":                    {rows: append(made(2, "x", "example.net", 3*day, named), made(1, "y", "", day, named, onTheWay)...), reason: reasonNames, in: 4 * day},
		"three, one of them over a week old":       {rows: append(made(2, "x", "example.net", 3*day, named), made(1, "y", "", 7*day, named)...)},
		"a renewal does not count":                 {rows: made(60, "x", "example.net", 3*day, named), exempt: true},
		"a project below the site's zone":          {rows: made(5, "p", "apps.example.net", 2*day), site: Site{Zones: []string{"apps.example.net"}}, reason: reasonProject, in: 5 * day},
		"another project's share":                  {rows: made(5, "x", "apps.example.net", 2*day), site: Site{Zones: []string{"apps.example.net"}}},
		"a project beside the site's zone":         {rows: made(5, "p", "example.net", 2*day), site: Site{Zones: []string{"apps.example.net"}}},
		"39 of a domain":                           {rows: made(39, "x", "example.net", 3*day)},
		"40 of a domain":                           {rows: made(40, "x", "example.net", 3*day), reason: reasonDomain, in: 4 * day, message: "example.net"},
		"40 of another domain":                     {rows: made(40, "x", "example.net", 3*day, other)},
		"a smaller reserve":                        {rows: made(44, "x", "example.net", 3*day), site: Site{Reserve: 5}},
		"a reserve below the least":                {rows: made(45, "x", "example.net", 3*day), site: Site{Reserve: 1}, reason: reasonDomain, in: 4 * day},
		"the operator uses the reserve":            {rows: made(49, "x", "example.net", 3*day), owner: dnsnames.Site},
		"and no more":                              {rows: made(50, "x", "example.net", 3*day), owner: dnsnames.Site, reason: reasonDomain, in: 4 * day},
		"behind one that waits":                    {rows: append(made(39, "x", "example.net", 3*day), made(1, "y", "example.net", 0, waiting)...), reason: reasonDomain, in: 4 * day},
		"behind two that wait":                     {rows: append(made(39, "x", "example.net", 3*day), made(2, "y", "example.net", 0, waiting)...), reason: reasonDomain, in: 4*day + time.Hour},
		"before one that waits":                    {rows: append(made(39, "x", "example.net", 3*day), made(1, "y", "example.net", 0, waiting, newer)...)},
		"beside one that waits for its own":        {rows: append(made(39, "x", "example.net", 3*day), made(1, "y", "example.net", 0, waiting, forNames)...)},
		"beside one that waits for another domain": {rows: append(made(39, "x", "example.net", 3*day), made(1, "y", "example.net", 0, waiting, forCom)...)},
		"the operator behind ten projects":         {rows: append(made(40, "x", "example.net", 3*day), made(10, "y", "example.net", 0, waiting)...), owner: dnsnames.Site},
		"the operator, all used":                   {rows: append(made(50, "x", "example.net", 3*day), made(10, "y", "example.net", 0, waiting)...), owner: dnsnames.Site, reason: reasonDomain, in: 4 * day},
		"the operator behind its own":              {rows: append(made(49, "x", "example.net", 3*day), made(1, dnsnames.Site, "example.net", 0, waiting)...), owner: dnsnames.Site, reason: reasonDomain, in: 4 * day},
		"a project behind the operator":            {rows: append(made(39, "x", "example.net", 3*day), made(1, dnsnames.Site, "example.net", 0, waiting)...), reason: reasonDomain, in: 4 * day},
		"behind one for these names":               {rows: append(made(2, "x", "example.net", 3*day, named), made(1, "y", "", 0, because(reasonNames), named)...), reason: reasonNames, in: 4 * day},
		"before one for these names":               {rows: append(made(2, "x", "example.net", 3*day, named), made(1, "y", "", 0, because(reasonNames), named, newer)...)},
		"behind one for other names":               {rows: append(made(2, "x", "example.net", 3*day, named), made(1, "y", "example.net", 0, because(reasonNames))...)},
		"behind one of the project":                {rows: append(made(4, "p", "apps.example.net", 2*day), made(1, "p", "apps.example.net", 0, because(reasonProject))...), site: apps, reason: reasonProject, in: 5 * day},
		"beside one of another project":            {rows: append(made(4, "p", "apps.example.net", 2*day), made(1, "x", "apps.example.net", 0, because(reasonProject))...), site: apps},
		"a project's own domain":                   {rows: made(5, "p", "apps.example.net", 2*day), site: apps, name: "www.example.net"},
		"behind one of today":                      {rows: append(made(19, "p", "example.net", 20*time.Hour, asked), made(1, "p", "example.net", 0, because(reasonDay))...), reason: reasonDay, in: 4 * time.Hour},
		"beside another's of today":                {rows: append(made(19, "p", "example.net", 20*time.Hour, asked), made(1, "x", "example.net", 0, because(reasonDay))...)},
		"20 asked for, a second try":               {rows: made(20, "p", "example.net", 20*time.Hour, asked), try: 2},
		"20 asked for today":                       {rows: made(20, "p", "example.net", 20*time.Hour, asked), reason: reasonDay, in: 4 * time.Hour},
		"20 asked for, renewals too":               {rows: made(20, "p", "example.net", 20*time.Hour, asked), exempt: true, reason: reasonDay, in: 4 * time.Hour},
		"20 tries of the engine's own":             {rows: made(20, "p", "example.net", 20*time.Hour, noCertificate)},
		"20 asked for by another":                  {rows: made(20, "x", "example.net", 20*time.Hour, asked)},
	} {
		o := &Order{ID: "o", Owner: "p", Names: []string{"shop.apps.example.net"}, Domains: []string{"example.net"}, Try: max(c.try, 1), CreatedAt: now, Exempt: c.exempt}
		if c.name != "" {
			o.Names = []string{c.name}
		}
		if c.owner != "" {
			o.Owner = c.owner
		}
		slices.Reverse(c.rows) // the order in which they are read says nothing
		h := decide(o, c.rows, c.site, now)
		if h == nil {
			h = &hold{}
		}
		if h.reason != c.reason || h.delay != c.in || !strings.Contains(h.message, c.message) {
			t.Errorf("%s: %q for %v (%s), want %q for %v", name, h.reason, h.delay, h.message, c.reason, c.in)
		}
	}
}

// What the authority says gets into no sentence, and the time it names is kept within bounds.
func TestExplain(t *testing.T) {
	const secret = "secret words"
	a := &attempt{o: &Order{Names: []string{"*.example.org"}}}
	made := func(name string) proto.Authorization {
		return proto.Authorization{Identifier: proto.Identifier{Type: "dns", Value: name}}
	}
	for _, c := range []struct {
		p    proto.Problem
		want string
	}{
		{proto.Problem{Type: "urn:ietf:params:acme:error:" + secret, Title: secret, Detail: secret}, "The certificate authority refused the order"},
		{proto.Problem{Type: proto.ProblemTypeDNS, Detail: secret, Resource: made(secret)}, "The authority did not find the proof in the DNS of one of the names"},
		{proto.Problem{Type: proto.ProblemTypeDNS, Detail: secret, Resource: made("example.org")}, "The authority did not find the proof in the DNS of example.org"},
	} {
		if h, failed := a.explain(c.p); h.message != c.want || !failed {
			t.Errorf("%+v: %q", c.p, h.message)
		}
	}
	for says, want := range map[time.Duration]time.Duration{0: time.Hour, time.Second: time.Minute, 2 * time.Hour: 2 * time.Hour, 1000 * time.Hour: 8 * 24 * time.Hour} {
		a.retryAfter = says
		if h, failed := a.explain(proto.Problem{Type: proto.ProblemTypeRateLimited}); h.delay != want || failed {
			t.Errorf("the authority says %v: %v", says, h.delay)
		}
	}
}

func TestCleanNames(t *testing.T) {
	names, domains, err := cleanNames([]string{" B.Example.org. ", "*.example.co.uk", "bücher.example.org", "b.example.org"})
	if err != nil || !slices.Equal(names, []string{"*.example.co.uk", "b.example.org", "xn--bcher-kva.example.org"}) || !slices.Equal(domains, []string{"example.co.uk", "example.org"}) {
		t.Fatal(names, domains, err)
	}
	many := make([]string, 21)
	for i := range many {
		many[i] = fmt.Sprintf("n%d.example.org", i)
	}
	if _, _, err := cleanNames(many[:20]); err != nil {
		t.Fatal(err)
	}
	for _, ip := range []string{"192.0.2.1", "2001:db8::1"} {
		if _, _, err := cleanNames([]string{ip}); err == nil || !strings.Contains(err.Error(), "Enter domain names") {
			t.Errorf("%s: %v", ip, err)
		}
	}
	for _, bad := range [][]string{nil, many, {""}, {"localhost"}, {"co.uk"}, {"*.co.uk"}, {"*"}, {"*.*.example.org"}, {"a.*.example.org"},
		{"example.org:443"}, {"a_b.example.org"}, {"example.org/x"}, {"*.example.org", "www.example.org"}, {strings.Repeat(strings.Repeat("a", 60)+".", 4) + "example.org"}} {
		if _, _, err := cleanNames(bad); err == nil {
			t.Errorf("%v was taken", bad)
		}
	}
	if _, _, err := cleanNames([]string{"*.example.org", "example.org", "a.b.example.org"}); err != nil {
		t.Error(err)
	}
}

func TestCAARules(t *testing.T) {
	const account = "https://ca.test/account/1"
	rec := func(lines ...string) (set []caaRecord) {
		for _, l := range lines {
			tag, value, _ := strings.Cut(l, " ")
			r, ok := parseCAA(append([]byte{0, byte(len(tag))}, tag+value...))
			if !ok {
				t.Fatal(l)
			}
			set = append(set, r)
		}
		return set
	}
	for _, c := range []struct {
		set      []caaRecord
		wildcard bool
		tag      string
		ok       bool
	}{
		{rec("issue CA.test"), false, "issue", true},
		{rec("issue other.test"), false, "issue", false},
		{rec("issue other.test", "issue ca.test"), false, "issue", true},
		{rec("issue ;"), false, "issue", false},
		{rec("iodef mailto:a@example.org"), false, "issue", true},
		{rec("issue ca.test; accounturi=" + account), false, "issue", true},
		{rec("issue ca.test; accounturi=https://ca.test/account/2"), false, "issue", false},
		{rec("issue ca.test; accounturi=https://ca.test/account/2", "issue ca.test"), false, "issue", true},
		{rec("issue ca.test; validationmethods=http-01"), false, "issue", false},
		{rec("issue ca.test; validationmethods=http-01,dns-01"), false, "issue", true},
		{rec("issue ca.test", "issuewild ;"), true, "issuewild", false},
		{rec("issue ca.test", "issuewild ;"), false, "issue", true},
		{rec("issue ;", "issuewild ca.test"), true, "issuewild", true},
		{rec("issue ca.test"), true, "issue", true},
	} {
		if tag, ok := caaAllows(c.set, c.wildcard, []string{"ca.test"}, account); tag != c.tag || ok != c.ok {
			t.Errorf("%+v, wildcard %v: %s %v, want %s %v", c.set, c.wildcard, tag, ok, c.tag, c.ok)
		}
	}
	for _, bad := range [][]byte{nil, {0}, {0, 9, 'i'}} {
		if _, ok := parseCAA(bad); ok {
			t.Errorf("%v was read", bad)
		}
	}
}
