//go:build integration

package main

import (
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/testcontainers/testcontainers-go"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"

	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/audit"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
	"github.com/mutex-solutions/proxcloud/pkg/textcrypt"
)

// A start on the data of an older release writes what is certain about the providers, with an audit event for each field;
// the next start, with another default region, writes nothing. An empty database is no error.
func TestFillProvidersAtTheStart(t *testing.T) {
	pg, err := tcpostgres.Run(t.Context(), "postgres:17-alpine", tcpostgres.WithDatabase("f"), tcpostgres.WithUsername("u"), tcpostgres.WithPassword("p"), tcpostgres.BasicWaitStrategies())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = testcontainers.TerminateContainer(pg) })
	dsn, err := pg.ConnectionString(t.Context(), "sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	db, err := pgdoc.Connect(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close(context.Background()) })
	services := externalservice.NewService(externalservice.NewRepo(db), textcrypt.New("k"))
	var said strings.Builder
	log := slog.New(slog.NewTextHandler(&said, nil))
	fillProviders(services, audit.NewService(audit.NewRepo(db), log), "first", log)
	if said.Len() > 0 {
		t.Fatalf("on an empty database: %s", said.String())
	}
	for _, row := range []pgdoc.M{
		{"_id": "pve", "name": "pve", "type": externalservice.TypeCloud, "config": pgdoc.M{"provider": "proxmox"}},
		{"_id": "k8s", "name": "k8s", "type": externalservice.TypeCloud, "config": pgdoc.M{"provider": "kamaji", "cluster": pgdoc.M{"rwxGiB": 0, "pveApiUrl": "https://192.0.2.11:8006"}}},
	} {
		if _, err := db.C("externalService").InsertOne(t.Context(), row); err != nil {
			t.Fatal(err)
		}
	}
	for _, region := range []string{"first", "second"} {
		fillProviders(services, audit.NewService(audit.NewRepo(db), log), region, log)
	}
	pve, _ := services.Get(t.Context(), "pve")
	k8s, _ := services.Get(t.Context(), "k8s")
	if pve.PVERegion() != "first" || k8s.KamajiConfig().Defaults.ProxmoxServiceID != "pve" {
		t.Errorf("region %q, Proxmox provider %q", pve.PVERegion(), k8s.KamajiConfig().Defaults.ProxmoxServiceID)
	}
	if n, err := db.C("auditEvent").Count(t.Context(), pgdoc.M{"resourceType": "EXTERNAL_SERVICE"}); err != nil || n != 2 {
		t.Errorf("%d audit events, want one for each field (%v)", n, err)
	}
}
