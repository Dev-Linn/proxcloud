package admin

// The upstream withdrawal surface of the admin API (docs/template-updates.md
// §2a, design 7 D5): GET template-updates/catalog keeps reporting the
// verified catalog's withdrawn list (reason, advisory, package — what the UI
// banner E3 renders next to the existing Withdraw action), and GET
// template-updates/templates stays a pure listing (no refusal, no change) for
// a template whose digest the catalog withdrew upstream. The refusals
// themselves (409 digest_withdrawn_upstream at import, smoke, Publish and
// Publish all) are tested in internal/templateupdates.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/templateupdates"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
)

// Opt-in (TEMPLATEUPDATES_TEST_POSTGRES, a disposable loopback DSN).
func TestPGTemplateUpdatesWithdrawnReporting(t *testing.T) {
	dsn := os.Getenv("TEMPLATEUPDATES_TEST_POSTGRES")
	if dsn == "" {
		t.Skip("set TEMPLATEUPDATES_TEST_POSTGRES to a disposable loopback PostgreSQL DSN")
	}
	u, err := url.Parse(dsn)
	if err != nil || u.Hostname() != "127.0.0.1" {
		t.Fatal("loopback DSN required")
	}
	ctx := context.Background()
	adminPool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	name := "tuw_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := adminPool.Exec(ctx, "CREATE DATABASE "+pgx.Identifier{name}.Sanitize()); err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	db, err := pgdoc.Connect(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = db.Close(ctx)
		_, _ = adminPool.Exec(ctx, "DROP DATABASE "+pgx.Identifier{name}.Sanitize()+" WITH (FORCE)")
		adminPool.Close()
	})
	recs := templateupdates.PGReceipts{DB: db}
	if err := recs.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	smokes := templateupdates.PGSmokes{DB: db}
	if err := smokes.Ensure(ctx); err != nil {
		t.Fatal(err)
	}

	// A published template whose digest the site's catalog withdrew upstream.
	const withdrawnDigest = "sha256:5d3a865bae99f5b6c3f3e512ba42a825235c76ef0be8f20739d5fdce77da6371"
	payload := templateupdates.VMPayload{Version: 1, Package: "proxcloud-vm-ubuntu-2604", Tag: "ubuntu-2604-os-20261110120000-aaaaaaaaaaaa",
		Digest: withdrawnDigest, OS: "ubuntu-2604", Variant: "os", BuildVersion: "20261110120000",
		ServiceID: strings.Repeat("svc", 40), Node: "pve1", ImportStorage: "imp", DiskStorage: "disk"}
	id := uuid.NewString()
	if err := recs.Save(ctx, &templateupdates.Receipt{ID: id, Kind: "vm", Payload: payload,
		Step: templateupdates.StepSucceeded, VMID: 9201, CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}

	svc := &templateupdates.Service{Receipts: recs, Smokes: smokes, VMEnabled: true}
	h := &Handler{adminIssuer: "operator-realm"}
	h.SetTemplateUpdates(svc)
	r := tuRouter(h)
	op := &httpx.RequestContext{Sub: "operator", Issuer: "operator-realm"}

	// The templates listing: the withdrawn template is listed like any other
	// (the state derives from the provider rows the handler reads; with no
	// provider wired it is the unreadable placeholder) — never a refusal.
	w := tuDo(r, "GET", "/admin/template-updates/templates", "", op)
	if w.Code != http.StatusOK {
		t.Fatalf("templates: %d %s", w.Code, w.Body.String())
	}
	var listed struct {
		Data struct {
			Items []map[string]any `json:"items"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &listed); err != nil {
		t.Fatal(err)
	}
	var found map[string]any
	for _, item := range listed.Data.Items {
		if item["id"] == id {
			found = item
		}
	}
	if found == nil || found["digest"] != withdrawnDigest || found["package"] != payload.Package {
		t.Fatalf("the published template is not listed: %s", w.Body.String())
	}

	// The catalog status without a reader (off): the site is "off", the
	// listing empty — no withdrawn data is invented. (A verified catalog's
	// withdrawn list is reported by the same route; its content is the
	// store-level test in internal/templateupdates.)
	w = tuDo(r, "GET", "/admin/template-updates/catalog", "", op)
	if w.Code != http.StatusOK {
		t.Fatalf("catalog: %d %s", w.Code, w.Body.String())
	}
	var status struct {
		Data struct {
			Mode      string            `json:"mode"`
			Source    string            `json:"source"`
			Withdrawn []json.RawMessage `json:"withdrawn"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &status); err != nil {
		t.Fatal(err)
	}
	if status.Data.Mode != "off" || len(status.Data.Withdrawn) != 0 {
		t.Fatalf("off status: %s", w.Body.String())
	}

	// The local blocklist stays its own surface: nothing upstream put this
	// digest there.
	b, err := recs.Blocked(ctx, withdrawnDigest)
	if err != nil || b != nil {
		t.Fatalf("blocklist: %v %v", b, err)
	}
}
