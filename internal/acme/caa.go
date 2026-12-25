package acme

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"

	"golang.org/x/net/dns/dnsmessage"

	"github.com/mutex-solutions/proxcloud/internal/cloud/powerdns"
)

const typeCAA = dnsmessage.Type(257)

// caaRecord is a CAA record (RFC 8659) of the tags issue and issuewild: who may issue, and under which conditions
// (RFC 8657).
type caaRecord struct {
	tag, issuer string
	params      map[string]string
}

func parseCAA(data []byte) (r caaRecord, ok bool) {
	if len(data) < 2 || len(data) < 2+int(data[1]) {
		return r, false
	}
	r.tag = strings.ToLower(string(data[2 : 2+data[1]]))
	parts := strings.Split(string(data[2+data[1]:]), ";")
	r.issuer, r.params = strings.ToLower(strings.TrimSpace(parts[0])), map[string]string{}
	for _, p := range parts[1:] {
		k, v, _ := strings.Cut(p, "=")
		r.params[strings.ToLower(strings.TrimSpace(k))] = strings.TrimSpace(v)
	}
	return r, true
}

// permits says whether the record lets the authority issue for the account with a DNS-01 challenge.
func (r caaRecord) permits(issuers []string, account string) bool {
	if uri, bound := r.params["accounturi"]; bound && uri != account {
		return false
	}
	if methods, bound := r.params["validationmethods"]; bound && !slices.Contains(strings.Split(methods, ","), "dns-01") {
		return false
	}
	return slices.ContainsFunc(issuers, func(id string) bool { return strings.EqualFold(id, r.issuer) })
}

// caaAllows applies the records that stand for a name. tag is the kind that decided: issuewild, where there is one, decides
// for a wildcard alone. Records of the kind add up; without any, everybody may issue.
func caaAllows(set []caaRecord, wildcard bool, issuers []string, account string) (tag string, ok bool) {
	tag = "issue"
	if wildcard && slices.ContainsFunc(set, func(r caaRecord) bool { return r.tag == "issuewild" }) {
		tag = "issuewild"
	}
	ok = true
	for _, r := range set {
		if r.tag == tag {
			if r.permits(issuers, account) {
				return tag, true
			}
			ok = false
		}
	}
	return tag, ok
}

// caaMissing are the CAA records without which the authority refuses one of the names, as the lines to add, at the name
// where the rules stand now: a new set further down would switch the customer's own rules off, and beside an alias (CNAME)
// no other record can stand. With the account in it a line lets this project in and nobody else. A lookup that fails decides
// nothing about its name: the authority looks itself.
func (e *Engine) caaMissing(ctx context.Context, issuers []string, account string, names []string) []string {
	if len(issuers) == 0 {
		return nil
	}
	type policy struct {
		owner string // the name asked for, or the one its aliases lead to
		set   []caaRecord
	}
	var lines []string
	known := map[string]policy{}
	for _, name := range names {
		at, wildcard := strings.CutPrefix(name, "*.")
		for more := true; more; _, at, more = strings.Cut(at, ".") {
			p, ok := known[at]
			if !ok {
				answers, err := e.lookup(ctx, at, typeCAA)
				if err != nil {
					slog.Warn("certificate order: CAA records not checked", "name", at, "err", err)
					break
				}
				for _, a := range answers {
					if body, ok := a.Body.(*dnsmessage.UnknownResource); ok && a.Header.Type == typeCAA {
						if r, ok := parseCAA(body.Data); ok {
							p.owner, p.set = strings.ToLower(strings.TrimSuffix(a.Header.Name.String(), ".")), append(p.set, r)
						}
					}
				}
				known[at] = p
			}
			if len(p.set) == 0 {
				continue
			}
			if tag, ok := caaAllows(p.set, wildcard, issuers, account); !ok {
				line := p.owner + ` CAA 0 ` + tag + ` "` + issuers[0] + `; accounturi=` + account + `"`
				if !slices.Contains(lines, line) {
					lines = append(lines, line)
				}
			}
			break
		}
	}
	return lines
}

// lookup asks the resolvers in turn; the first answer counts.
func (e *Engine) lookup(ctx context.Context, name string, typ dnsmessage.Type) ([]dnsmessage.Resource, error) {
	err := errors.New("no resolver is set")
	for _, r := range e.Resolvers {
		var answers []dnsmessage.Resource
		if answers, err = powerdns.Query(ctx, r, name+".", typ); err == nil {
			return answers, nil
		}
	}
	return nil, err
}

// visible says whether every resolver that answers shows the TXT value, behind an alias too. A resolver that does not
// answer is not waited for.
func (e *Engine) visible(ctx context.Context, fqdn, value string) bool {
	for _, r := range e.Resolvers {
		answers, err := powerdns.Query(ctx, r, fqdn+".", dnsmessage.TypeTXT)
		if err == nil && !slices.ContainsFunc(answers, func(a dnsmessage.Resource) bool {
			txt, ok := a.Body.(*dnsmessage.TXTResource)
			return ok && strings.Join(txt.TXT, "") == value
		}) {
			return false
		}
	}
	return true
}
