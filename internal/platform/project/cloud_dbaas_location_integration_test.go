//go:build integration

package project

import (
	"context"
	"strings"
	"testing"

	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
	"github.com/mutex-solutions/proxcloud/pkg/textcrypt"
)

// Two clusters have a storage profile of one name, on disks of another class. A database is held to the profile of the
// cluster its provider belongs to; a provider that belongs to none known is held to both, as before.
func TestDatabaseStorageClassOfItsOwnLocation(t *testing.T) {
	ctx := context.Background()
	db, _ := serverJobDB(ctx, t, nil)
	profile := func(closed bool) pgdoc.M {
		p := pgdoc.M{"storages": pgdoc.M{"*": "store"}}
		if closed {
			p["dbaas"] = false
		}
		return pgdoc.M{"provider": "proxmox", "storageProfiles": pgdoc.M{"std": p}}
	}
	for id, cfg := range map[string]pgdoc.M{"loc-a": profile(false), "loc-b": profile(true)} {
		if _, err := db.C("externalService").InsertOne(ctx, pgdoc.M{"_id": id, "name": id, "type": externalservice.TypeCloud, "config": cfg}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.C("platformInstallation").InsertOne(ctx, pgdoc.M{"_id": "pi-a", "serviceId": "loc-a"}); err != nil {
		t.Fatal(err)
	}
	h := &Handler{esSvc: externalservice.NewService(externalservice.NewRepo(db), textcrypt.New("k"))}
	for _, tc := range []struct {
		name    string
		cfg     map[string]any
		refused bool
	}{
		{"names A", map[string]any{"proxmoxServiceId": "loc-a"}, false},
		{"names B", map[string]any{"proxmoxServiceId": "loc-b"}, true},
		{"made by A's installation, whatever it names", map[string]any{"platformInstallationId": "pi-a", "proxmoxServiceId": "loc-b"}, false},
		{"names none", map[string]any{}, true},
		{"names one that is gone", map[string]any{"proxmoxServiceId": "gone"}, true},
	} {
		tc.cfg["provider"] = "dbaas"
		msg := h.dbaasStorageRefusal(ctx, &externalservice.ExternalService{ID: "db", Config: tc.cfg}, "std")
		if (msg != "") != tc.refused || tc.refused && !strings.Contains(msg, "does not allow databases") {
			t.Errorf("%s: %q, refused %v", tc.name, msg, tc.refused)
		}
	}
}
