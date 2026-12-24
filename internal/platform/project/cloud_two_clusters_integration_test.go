//go:build integration

package project

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/testcontainers/testcontainers-go"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"

	"github.com/mutex-solutions/proxcloud/internal/cloud"
	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
	"github.com/mutex-solutions/proxcloud/pkg/textcrypt"
)

// A network named by its row's id is one of the provider the server, balancer or cluster is made on: the row of another
// Proxmox answers 409 with the reason. By its vnet it is looked up on that provider alone. A row that was stored
// without a provider is taken as before.
func TestANetworkOfTheOtherClusterIsRefused(t *testing.T) {
	ctx := context.Background()
	pgc, err := tcpostgres.Run(ctx, "postgres:17-alpine", tcpostgres.WithDatabase("net"), tcpostgres.WithUsername("u"), tcpostgres.WithPassword("p"), tcpostgres.BasicWaitStrategies())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = testcontainers.TerminateContainer(pgc) }()
	dsn, _ := pgc.ConnectionString(ctx, "sslmode=disable")
	db, err := pgdoc.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(ctx)
	h := &Handler{cloud: cloud.NewRepo(db), esSvc: externalservice.NewService(externalservice.NewRepo(db), textcrypt.New("test-key"))}
	for _, id := range []string{"a", "b"} {
		if _, err := db.C("externalService").InsertOne(ctx, pgdoc.M{"_id": id, "name": id, "type": externalservice.TypeCloud,
			"config": pgdoc.M{"provider": "proxmox", "regions": pgdoc.M{"r-" + id: pgdoc.M{"displayName": "City " + id}}}}); err != nil {
			t.Fatal(err)
		}
	}
	a, err := h.esSvc.Get(ctx, "a")
	if err != nil {
		t.Fatal(err)
	}
	proj := &Project{ID: "p1", Services: []any{map[string]any{"serviceId": "a", "region": "r-a"}, map[string]any{"serviceId": "b", "region": "r-b"}}}
	ids := map[string]string{}
	for service, vnet := range map[string]string{"a": "va", "b": "vb", "": "vc"} {
		row, err := h.cloud.Insert(ctx, &cloud.CloudResource{ServiceID: service, ProjectID: "p1", Type: cloud.TypeNetwork, ExternalID: vnet,
			Data: map[string]any{"network": map[string]any{"name": "net-" + service, "vnet": vnet, "zone": "z"}}})
		if err != nil {
			t.Fatal(err)
		}
		ids[vnet] = row.ID
	}
	const elsewhere = "Network net-b is in another location (City b). Choose one in City a"
	for _, tt := range []struct {
		ref, vnet string
		status    int // of the refusal, for a cluster's network; a server's or balancer's caller answers 400 for ""
		msg       string
	}{
		{ids["va"], "va", 0, ""}, {"va", "va", 0, ""}, {ids["vc"], "vc", 0, ""},
		{ids["vb"], "", http.StatusConflict, elsewhere},
		{"vb", "", http.StatusBadRequest, "Select one of this project's networks for the worker nodes"},
	} {
		vnet, herr := h.pveResolveBridge(ctx, a, proj, map[string]any{"networkIds": []any{tt.ref}})
		if vnet != tt.vnet || (herr != nil) != (tt.status == http.StatusConflict) || (herr != nil && (herr.Status != http.StatusConflict || herr.Msg != elsewhere)) {
			t.Errorf("server on %q: %q, %v, want %q", tt.ref, vnet, herr, tt.vnet)
		}
		vnet, _, err := h.kamajiNetwork(ctx, proj, a, tt.ref)
		var he *httpx.HTTPError
		if vnet != tt.vnet || errors.As(err, &he) != (tt.status != 0) || (he != nil && (he.Status != tt.status || he.Msg != tt.msg)) {
			t.Errorf("cluster on %q: %q, %v, want %q or %d %q", tt.ref, vnet, err, tt.vnet, tt.status, tt.msg)
		}
	}
}
