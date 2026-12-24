package dnsnames

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The domains of a token come page by page, with the token in the header and never in the address.
func TestZonesReadsEveryPage(t *testing.T) {
	pages := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pages++
		if r.Header.Get("Authorization") != "Bearer tok" || strings.Contains(r.URL.String(), "tok") {
			t.Errorf("request %s with %q", r.URL, r.Header.Get("Authorization"))
		}
		var page int
		_, _ = fmt.Sscan(r.URL.Query().Get("page"), &page)
		n := cfPerPage
		if page == 3 {
			n = 7
		}
		var zones []string
		for i := range n {
			zones = append(zones, fmt.Sprintf(`{"id":"z%d-%d","name":"d%d-%d.example.org","status":"active"}`, page, i, page, i))
		}
		fmt.Fprintf(w, `{"success":true,"errors":[],"result":[%s],"result_info":{"total_pages":3}}`, strings.Join(zones, ","))
	}))
	defer srv.Close()
	zones, err := cloudflare{srv.URL, "tok"}.zones(context.Background())
	if err != nil || len(zones) != 2*cfPerPage+7 || pages != 3 || zones[len(zones)-1].Name != "d3-6.example.org" {
		t.Fatalf("%d zones in %d pages, err %v", len(zones), pages, err)
	}
}

// A clear no is told from a fault: only after a clear no is it known that nothing was written.
func TestRefusalAndOutage(t *testing.T) {
	for _, tc := range []struct {
		status         int
		body           string
		refused, token bool
	}{
		{403, `{"success":false,"errors":[{"code":9109}]}`, true, true},
		{400, `{"success":false,"errors":[{"code":6003}]}`, true, true},
		{400, `{"success":false,"errors":[{"code":81054}]}`, true, false},
		{200, `{"success":false,"errors":[{"code":10000}]}`, true, true},
		{403, `<html>`, true, true},
		{429, `{"success":false,"errors":[{"code":10000}]}`, false, false},
		{503, `<html>`, false, false},
		{302, ``, false, false},
		{200, `<html>`, false, false},
		{200, `{"success":true,"result":{"id":""}}`, false, false},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Location", "/elsewhere")
			w.WriteHeader(tc.status)
			_, _ = w.Write([]byte(tc.body))
		}))
		_, err := cloudflare{srv.URL, "tok"}.addTXT(context.Background(), "z", "a.example.org", "v")
		srv.Close()
		var no *refusal
		if got := errors.As(err, &no); err == nil || got != tc.refused || got == errors.Is(err, errUnavailable) || got && no.token() != tc.token {
			t.Errorf("%d %s: %v", tc.status, tc.body, err)
		}
	}
}

func TestZoneOf(t *testing.T) {
	zones := []Zone{{Name: "example.org", ZoneID: "1"}, {Name: "example.org", ZoneID: "2", Active: true}, {Name: "sub.example.org", ZoneID: "3"}}
	for name, want := range map[string]string{
		"example.org": "2", "shop.example.org": "2", "a.sub.example.org": "3", "sub.example.org": "3", "notexample.org": "", "org": "",
	} {
		got := ""
		if z := zoneOf(zones, name); z != nil {
			got = z.ZoneID
		}
		if got != want {
			t.Errorf("%s: zone %q, want %q", name, got, want)
		}
	}
}

func TestChallengeName(t *testing.T) {
	for in, want := range map[string]string{
		"shop.example.org": "_acme-challenge.shop.example.org", "*.Example.org.": "_acme-challenge.example.org",
		"bücher.example": "_acme-challenge.xn--bcher-kva.example",
		"":               "", "org": "", "a b.example.org": "", "*.*.example.org": "", "a/b.example.org": "", strings.Repeat("a.", 125) + "org": "",
	} {
		if _, got, err := challengeName(in); got != want || (err == nil) != (want != "") {
			t.Errorf("%q: %q, %v", in, got, err)
		}
	}
}
