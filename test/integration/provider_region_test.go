//go:build integration

package integration

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
)

const regionError = "config.region is required when config.regions names more than one region"

func TestProviderRegionUpdate(t *testing.T) {
	rig := newAttachRig(t)
	mustInsert(t, rig.db, "externalService", pgdoc.M{
		"_id": "dns", "type": "CLOUD", "config": pgdoc.M{
			"provider": "powerdns", "regions": pgdoc.M{"east": pgdoc.M{}, "west": pgdoc.M{}},
		},
	})
	put := func(config string, want int) {
		t.Helper()
		code, out := rig.do(t, http.MethodPut, "/admin/service/dns", `{"config":`+config+`}`)
		if code != want || (code == http.StatusBadRequest && !strings.Contains(fmt.Sprint(out), regionError)) {
			t.Errorf("update with %s: got %d %v, want %d", config, code, out, want)
		}
	}
	put(`{"attachToNewProjects":false}`, http.StatusOK)
	put(`{"region":"west"}`, http.StatusOK)
	put(`{"regions":{"north":{},"west":{}}}`, http.StatusOK)
	put(`{"region":null,"attachToNewProjects":true}`, http.StatusBadRequest)
	es, err := rig.esSvc.Get(t.Context(), "dns")
	if err != nil || es.Config["region"] != "west" || es.AttachToNewProjects() {
		t.Errorf("expected west and attachment off after refused save: %v %v", es, err)
	}
	put(`{"regions":{"north":{}},"region":""}`, http.StatusOK)
	put(`{"regions":{"east":{},"west":{}}}`, http.StatusBadRequest)
}

func TestProviderRegionCreate(t *testing.T) {
	rig := newAttachRig(t)
	for _, tc := range []struct {
		config string
		want   int
	}{
		{`"regions":{"east":{},"west":{}}`, http.StatusBadRequest},
		{`"regions":{"east":{}}`, http.StatusOK},
		{`"regions":{"east":{},"west":{}},"region":"west"`, http.StatusOK},
	} {
		code, out := rig.do(t, http.MethodPost, "/admin/service", `{"name":"dns","config":{"provider":"powerdns",`+tc.config+`}}`)
		if code != tc.want || (code == http.StatusBadRequest && !strings.Contains(fmt.Sprint(out), regionError)) {
			t.Errorf("create with %s: got %d %v, want %d", tc.config, code, out, tc.want)
		}
	}
}
