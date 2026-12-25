package acme

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/cloud/dnsnames"
	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
)

// Let's Encrypt makes 50 new certificates in 7 days for one registered domain and 5 for one set of names, whoever asks
// (https://letsencrypt.org/docs/rate-limits/). The portal counts its own from the rows and stays below, for all projects
// together: names the platform gives away lie below the operator's own domain, so all customers share its 50.
const (
	week           = 7 * 24 * time.Hour
	perDomain      = 50 // in 7 days
	perNames       = 3  // in 7 days, of the authority's 5
	perProject     = 5  // in 7 days, below the site's zones
	perDay         = 20 // asked for by one owner in 24 hours: a bound for a loop, here or in a customer's script
	DefaultReserve = 10
	MinReserve     = 5
)

// Site is what the operator decides about the limits.
type Site struct {
	// Zones are the domains the platform gives names below, e.g. apps.example.net.
	Zones []string
	// Reserve is how many of a domain's 50 projects leave to the operator, whose certificates made elsewhere the portal does
	// not see. 0: DefaultReserve. At least MinReserve.
	Reserve int
}

// Why an order waits before it starts. All but these wait for NextTryAt; an order with one of these looks again at least
// once an hour, since the reason may be gone earlier.
const (
	reasonCAA     = "caa"
	reasonDay     = "daily_limit"
	reasonNames   = "names_limit"
	reasonProject = "project_limit"
	reasonDomain  = "domain_limit"
)

func looksAgain(reason string) bool {
	return slices.Contains([]string{reasonCAA, reasonDay, reasonNames, reasonProject, reasonDomain}, reason)
}

// hold is why an order cannot go on now, and for how long.
type hold struct {
	reason, message string
	domain          string // whose weekly limit, for reasonDomain
	records         []string
	delay           time.Duration
	unlinked        bool // the next try does not name the certificate it replaces
}

// spent is when the row's certificate counted, if it counts now. One that is on its way counts as made now.
func (o *Order) spent(now time.Time) (time.Time, bool) {
	switch {
	case o.Exempt:
		return time.Time{}, false
	case o.FinalizingAt != nil:
		return *o.FinalizingAt, now.Sub(*o.FinalizingAt) < week
	}
	return now, o.StartedAt != nil && o.Result == ""
}

func (o *Order) under(zones []string) bool {
	return slices.ContainsFunc(o.Names, func(name string) bool {
		return slices.ContainsFunc(zones, func(z string) bool { return name == z || strings.HasSuffix(name, "."+z) })
	})
}

func (o *Order) before(p *Order) bool {
	if !o.CreatedAt.Equal(p.CreatedAt) {
		return o.CreatedAt.Before(p.CreatedAt)
	}
	return o.ID < p.ID
}

// decide says whether o may start now (nil), given the other rows that count. A free place goes to the order that waits for
// it longest: whoever came later is held as if those before it had their places already.
func decide(o *Order, rows []Order, site Site, now time.Time) *hold {
	// full holds o when used and the orders ahead of it leave no room; ends are when the used ones stop to count, and may says
	// which of the orders that wait for the same reason could take the place.
	full := func(ends []time.Time, limit int, reason, message string, may func(*Order) bool) *hold {
		over := len(ends) - limit
		for i := range rows {
			if r := &rows[i]; r.Result == "" && r.StartedAt == nil && r.Reason == reason && r.before(o) && may(r) {
				over++
			}
		}
		if over < 0 {
			return nil
		}
		free := now.Add(week)
		if slices.SortFunc(ends, time.Time.Compare); over < len(ends) {
			free = ends[over]
		}
		return &hold{reason: reason, message: message, delay: free.Sub(now)}
	}
	// used are the ends of the certificates in the last 7 days that match.
	used := func(match func(*Order) bool) (ends []time.Time) {
		for i := range rows {
			if at, ok := rows[i].spent(now); ok && match(&rows[i]) {
				ends = append(ends, at.Add(week))
			}
		}
		return ends
	}
	own := func(r *Order) bool { return r.Owner == o.Owner }
	if o.Try == 1 {
		var ends []time.Time
		for _, r := range rows {
			if own(&r) && r.Try == 1 && r.StartedAt != nil && now.Sub(*r.StartedAt) < 24*time.Hour {
				ends = append(ends, r.StartedAt.Add(24*time.Hour))
			}
		}
		if h := full(ends, perDay, reasonDay, fmt.Sprintf("Certificates were ordered %d times in 24 hours, the most that is allowed", perDay), own); h != nil {
			return h
		}
	}
	if o.Exempt {
		return nil
	}
	same := func(r *Order) bool { return slices.Equal(r.Names, o.Names) }
	if h := full(used(same), perNames, reasonNames,
		fmt.Sprintf("Certificates for exactly these names were ordered %d times in 7 days. The authority refuses more after a few", perNames), same); h != nil {
		return h
	}
	limit := perDomain
	if o.Owner != dnsnames.Site {
		limit -= max(cmp.Or(site.Reserve, DefaultReserve), MinReserve)
		if o.under(site.Zones) {
			if h := full(used(func(r *Order) bool { return own(r) && r.under(site.Zones) }), perProject, reasonProject,
				fmt.Sprintf("A project gets %d new certificates in 7 days for names of the platform", perProject), own); h != nil {
				return h
			}
		}
	}
	for _, d := range o.Domains {
		// The site does not stand behind projects: they wait for a place below the reserve, which is not what it waits for.
		h := full(used(func(r *Order) bool { return slices.Contains(r.Domains, d) }), limit, reasonDomain, "The weekly limit of the authority for "+d+" is used",
			func(r *Order) bool { return r.FullDomain == d && (o.Owner != dnsnames.Site || own(r)) })
		if h != nil {
			h.domain = d
			return h
		}
	}
	return nil
}

// limit is decide for o, on tc: orders that count against each other are decided one after the other.
func (e *Engine) limit(tc context.Context, o *Order, site Site, now time.Time) (*hold, error) {
	keys := append(slices.Clone(o.Domains), o.Owner)
	slices.Sort(keys)
	for _, k := range keys {
		if err := e.DB.LockXact(tc, "acme-limit:"+k); err != nil {
			return nil, err
		}
	}
	tx, err := e.DB.Tx(tc)
	if err != nil {
		return nil, err
	}
	// The hour more is for a try that started just before the 7 days and finalized within them.
	// ponytail: reads the whole table; an index on startedAt when a site has many thousand rows
	found, err := tx.Query(tc, `SELECT id, doc-'chain' FROM "`+orderTable+`" WHERE id<>$1 AND doc->>'authority'=$2 AND (doc->'domains' ?| $3 OR doc->>'projectId'=$4)
	 AND (NOT doc ? 'result' OR (doc->>'startedAt')::timestamptz > clock_timestamp()-interval '7 days 1 hour')`, o.ID, o.Authority, o.Domains, o.Owner)
	if err != nil {
		return nil, err
	}
	defer found.Close()
	var rows []Order
	for found.Next() {
		var id string
		var body []byte
		var r Order
		if err := found.Scan(&id, &body); err != nil {
			return nil, err
		}
		if err := pgdoc.Unmarshal(body, id, &r); err != nil {
			return nil, err
		}
		rows = append(rows, r)
	}
	if err := found.Err(); err != nil {
		return nil, err
	}
	return decide(o, rows, site, now), nil
}
