// Package dnsnames holds what the portal writes into DNS on somebody's behalf. Today: the DNS tokens of projects and of
// the site (credentials.go) and the small client of Cloudflare's API that checks them (cloudflare.go).
package dnsnames

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	cloudflareAPI = "https://api.cloudflare.com/client/v4"
	cfPerPage     = 50 // the most the zone list gives per page
	cfMaxPages    = 40
	cfMaxAnswer   = 8 << 20
)

// errUnavailable: Cloudflare did not answer, answered with a fault of its own, or wants us to slow down. What was asked
// for may or may not have happened.
var errUnavailable = errors.New("cloudflare is unavailable")

// errTooManyZones: the token sees more domains than one row should hold.
var errTooManyZones = errors.New("the token sees too many domains")

// refusal is a clear no of Cloudflare: nothing was changed. Its text stays out of answers and logs, the numbers do not.
type refusal struct{ status, code int }

func (e *refusal) Error() string {
	return fmt.Sprintf("cloudflare refused the request: status %d, code %d", e.status, e.code)
}

// token reports whether the token is what was refused (wrong, expired, withdrawn, or without the right), not the request.
func (e *refusal) token() bool {
	return e.status == http.StatusUnauthorized || e.status == http.StatusForbidden || slices.Contains([]int{6003, 6111, 9109, 10000}, e.code)
}

// cfClient follows no redirect, which would take the token to another host.
var cfClient = &http.Client{Timeout: 10 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

// cloudflare is Cloudflare's API with one token.
type cloudflare struct{ endpoint, token string }

type cfZone struct{ ID, Name, Status string }

type cfInfo struct {
	TotalPages int `json:"total_pages"`
}

func (c cloudflare) do(ctx context.Context, method, path string, query url.Values, in, out any) (cfInfo, error) {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return cfInfo{}, err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.endpoint+path+"?"+query.Encode(), body)
	if err != nil {
		return cfInfo{}, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Content-Type", "application/json")
	res, err := cfClient.Do(req)
	if err != nil {
		return cfInfo{}, fmt.Errorf("%w: %w", errUnavailable, err)
	}
	defer res.Body.Close()
	var answer struct {
		Success bool                 `json:"success"`
		Errors  []struct{ Code int } `json:"errors"`
		Result  json.RawMessage      `json:"result"`
		Info    cfInfo               `json:"result_info"`
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, cfMaxAnswer))
	if err == nil {
		err = json.Unmarshal(data, &answer)
	}
	switch {
	case res.StatusCode >= 500 || res.StatusCode == http.StatusTooManyRequests || res.StatusCode/100 == 3:
		return cfInfo{}, fmt.Errorf("%w: status %d", errUnavailable, res.StatusCode)
	case res.StatusCode/100 == 4, err == nil && !answer.Success:
		no := &refusal{status: res.StatusCode}
		if len(answer.Errors) > 0 {
			no.code = answer.Errors[0].Code
		}
		return cfInfo{}, no
	case err != nil:
		return cfInfo{}, fmt.Errorf("%w: an answer that is not its API's", errUnavailable)
	}
	if out != nil {
		if err := json.Unmarshal(answer.Result, out); err != nil {
			return cfInfo{}, fmt.Errorf("%w: an answer that is not its API's", errUnavailable)
		}
	}
	return answer.Info, nil
}

// zones lists every domain the token sees, page by page. Seeing one says nothing about writing to it.
func (c cloudflare) zones(ctx context.Context) ([]cfZone, error) {
	var all []cfZone
	for page := 1; page <= cfMaxPages; page++ {
		var zones []cfZone
		info, err := c.do(ctx, http.MethodGet, "/zones", url.Values{"page": {strconv.Itoa(page)}, "per_page": {strconv.Itoa(cfPerPage)}}, nil, &zones)
		if err != nil {
			return nil, err
		}
		all = append(all, zones...)
		if page >= info.TotalPages && (info.TotalPages > 0 || len(zones) < cfPerPage) {
			return all, nil
		}
	}
	return nil, errTooManyZones
}

// addTXT writes one TXT value beside those that stand at the name, and returns its record id.
func (c cloudflare) addTXT(ctx context.Context, zoneID, name, value string) (string, error) {
	var rec struct{ ID string }
	_, err := c.do(ctx, http.MethodPost, "/zones/"+url.PathEscape(zoneID)+"/dns_records", nil,
		map[string]any{"type": "TXT", "name": name, "content": `"` + value + `"`, "ttl": 60}, &rec)
	if err == nil && rec.ID == "" {
		err = fmt.Errorf("%w: a record without an id", errUnavailable)
	}
	return rec.ID, err
}

// removeTXT deletes the one record with this name and exactly this value; every other value at the name stays.
// found false: the list shows no such record. After a write whose answer was lost that may be too early to tell.
func (c cloudflare) removeTXT(ctx context.Context, zoneID, name, value string) (found bool, err error) {
	path := "/zones/" + url.PathEscape(zoneID) + "/dns_records"
	var recs []struct{ ID, Type, Name, Content string }
	if _, err := c.do(ctx, http.MethodGet, path, url.Values{"type": {"TXT"}, "name": {name}, "per_page": {"1000"}}, nil, &recs); err != nil {
		return false, err
	}
	for _, r := range recs {
		if r.Type == "TXT" && strings.EqualFold(r.Name, name) && strings.Trim(r.Content, `"`) == value {
			if err := c.deleteRecord(ctx, zoneID, r.ID); err != nil {
				return true, err
			}
			found = true
		}
	}
	return found, nil
}

func (c cloudflare) deleteRecord(ctx context.Context, zoneID, id string) error {
	_, err := c.do(ctx, http.MethodDelete, "/zones/"+url.PathEscape(zoneID)+"/dns_records/"+url.PathEscape(id), nil, nil, nil)
	if no := (*refusal)(nil); errors.As(err, &no) && no.status == http.StatusNotFound {
		return nil // gone already
	}
	return err
}
