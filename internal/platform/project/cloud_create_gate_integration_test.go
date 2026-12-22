//go:build integration

package project

import (
	"context"
	"errors"
	"testing"

	"github.com/testcontainers/testcontainers-go"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"

	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
)

// The gate a server create asks again before its VM gets its name reads the project as it is then, not as the request
// found it: a deletion or a suspension since refuses, and so does a project that is gone.
func TestCreateStillWantedReadsTheProjectNow(t *testing.T) {
	ctx := context.Background()
	pgc, err := tcpostgres.Run(ctx, "postgres:17-alpine", tcpostgres.WithDatabase("g"), tcpostgres.WithUsername("u"), tcpostgres.WithPassword("p"), tcpostgres.BasicWaitStrategies())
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

	h := &Handler{svc: NewService(NewRepo(db), nil, nil, nil, nil)}
	if _, err := db.C("project").InsertOne(ctx, pgdoc.M{"_id": "p1", "name": "p1", "status": StatusEnabled, "services": []any{}}); err != nil {
		t.Fatal(err)
	}
	status := func(s string) {
		t.Helper()
		if _, err := db.C("project").SetByID(ctx, "p1", pgdoc.M{"status": s}, nil); err != nil {
			t.Fatal(err)
		}
	}
	wanted := h.stillWanted("p1")
	if err := wanted(ctx); err != nil {
		t.Fatalf("an enabled project: %v", err)
	}
	status(StatusScheduledForDeletion)
	if err := wanted(ctx); !errors.Is(err, ErrProjectDeleting) {
		t.Fatalf("a project scheduled for deletion meanwhile: %v", err)
	}
	status(StatusDisabled)
	if err := wanted(ctx); err == nil {
		t.Fatal("a project suspended meanwhile lets the create finish")
	}
	if _, err := db.C("project").DeleteByID(ctx, "p1"); err != nil {
		t.Fatal(err)
	}
	if err := wanted(ctx); err == nil {
		t.Fatal("a project that is gone lets the create finish")
	}
}
