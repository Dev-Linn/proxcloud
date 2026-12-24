//go:build integration

package project

import (
	"context"
	"testing"
	"time"

	"github.com/testcontainers/testcontainers-go"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"

	"github.com/mutex-solutions/proxcloud/internal/cloud"
	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
)

// An upload through the portal writes the bucket's row when it ends, and has read it when it began. What was recorded in
// between stays: without it the charge would bill the time after an emptying at the size from before.
func TestBucketRefreshKeepsLaterChanges(t *testing.T) {
	ctx := context.Background()
	pgc, err := tcpostgres.Run(ctx, "postgres:17-alpine", tcpostgres.WithDatabase("bucket"), tcpostgres.WithUsername("u"), tcpostgres.WithPassword("p"), tcpostgres.BasicWaitStrategies())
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
	begun, err := h.cloud.Insert(ctx, &cloud.CloudResource{ProjectID: "p1", ServiceID: "s3", Region: "r1", ExternalID: "b1", Type: "BUCKET",
		Data: map[string]any{"name": "b1", "sizeInBytes": 100.0, "objectCount": 1.0}})
	if err != nil {
		t.Fatal(err)
	}
	emptied := time.Now().UTC().Add(-10 * time.Minute).Format(time.RFC3339)
	meanwhile := *begun
	meanwhile.Data = map[string]any{"name": "b1", "sizeInBytes": 0.0, "objectCount": 0.0,
		"pastUsage": []any{map[string]any{"until": emptied, "sizeInBytes": 100.0, "objectCount": 1.0}}}
	if _, err := h.cloud.Insert(ctx, &meanwhile); err != nil {
		t.Fatal(err)
	}

	h.storeBucket(ctx, begun, map[string]any{"name": "b1", "sizeInBytes": 1.0, "objectCount": 1.0})

	row, err := h.cloud.FindByID(ctx, begun.ID)
	if err != nil || row == nil {
		t.Fatal(row, err)
	}
	past, _ := row.Data["pastUsage"].([]any)
	if len(past) != 2 {
		t.Fatalf("pastUsage %v, want the emptying and the time it was empty", past)
	}
	first, second := past[0].(map[string]any), past[1].(map[string]any)
	if first["until"] != emptied || first["sizeInBytes"] != 100.0 || second["sizeInBytes"] != 0.0 || row.Data["sizeInBytes"] != 1.0 {
		t.Errorf("pastUsage %v, size %v", past, row.Data["sizeInBytes"])
	}
}
