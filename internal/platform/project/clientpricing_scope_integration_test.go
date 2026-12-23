//go:build integration

package project

import (
	"context"
	"testing"

	"github.com/testcontainers/testcontainers-go"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"

	"github.com/mutex-solutions/proxcloud/internal/cloud"
	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
)

// The price preview derives an instance's rated values from the cached server its resourceId names. That server must
// be the project's own: with any id accepted, a member of one project read the flavor of another tenant's server
// off the price.
func TestPricePreviewReadsOnlyTheProjectsOwnServer(t *testing.T) {
	ctx := context.Background()
	pgc, err := tcpostgres.Run(ctx, "postgres:17-alpine", tcpostgres.WithDatabase("price"), tcpostgres.WithUsername("u"), tcpostgres.WithPassword("p"), tcpostgres.BasicWaitStrategies())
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
	h := &Handler{cloud: cloud.NewRepo(db)}
	server := func(projectID string, vcpus int) string {
		id, err := db.C("cloudResource").InsertOne(ctx, pgdoc.M{"projectId": projectID, "serviceId": "svc", "type": cloud.TypeServer, "externalId": projectID + "-vm",
			"data": pgdoc.M{"flavorName": "f", "server": pgdoc.M{"flavor": pgdoc.M{"name": "f", "vcpus": vcpus, "ram": 2048, "disk": 20}}}})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	mine, theirs := server("p-mine", 2), server("p-theirs", 64)

	if vals, err := h.resourceValues(ctx, "p-mine", pricingResourceReq{ResourceID: mine, ResourceType: "instance"}); err != nil || vals == nil || vals["instance_type"] != "f" {
		t.Fatalf("the project's own server is not rated from its flavor: %v (%v)", vals, err)
	}
	if vals, err := h.resourceValues(ctx, "p-mine", pricingResourceReq{ResourceID: theirs, ResourceType: "instance"}); err != nil || vals != nil {
		t.Fatalf("another project's server was read for the preview: %v (%v)", vals, err)
	}
	if vals, err := h.resourceValues(ctx, "p-mine", pricingResourceReq{ResourceID: "no-such-id", ResourceType: "instance"}); err != nil || vals != nil {
		t.Fatalf("an unknown id: %v (%v)", vals, err)
	}
	// Values the caller sends are rated as sent, whatever id comes with them.
	sent := map[string]any{"vcpus": 1}
	if vals, err := h.resourceValues(ctx, "p-mine", pricingResourceReq{ResourceID: theirs, ResourceType: "instance", Values: sent}); err != nil || len(vals) != 1 || vals["vcpus"] != 1 {
		t.Fatalf("sent values: %v (%v)", vals, err)
	}
}
