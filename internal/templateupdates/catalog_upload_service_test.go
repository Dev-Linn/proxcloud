package templateupdates

// The air-gapped upload through the service façade (design 6.5, v0.15.3):
// the whole path runs offline — the registry double and the trusted-root
// refresh both fail the test if they are touched — and the accepted catalog
// is stored, audited and reported with its source.

import (
	"context"
	"testing"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/platform/audit"
)

func TestPGCatalogUploadServiceOffline(t *testing.T) {
	db, s := uploadDB(t)
	raw := uploadExample(t, "20261212100000")
	network := catalogSourceFunc(func(context.Context, string) (catalogBytes, error) {
		t.Fatal("the upload path made a registry request")
		return catalogBytes{}, nil
	})
	r := &CatalogReader{store: s, now: time.Now, registry: network,
		refreshRoot: func(context.Context) error { t.Fatal("the upload path refreshed the trusted root"); return nil }}
	svc := &Service{Catalog: r}
	req := uploadRequest(raw)
	res, err := svc.UploadCatalog(t.Context(), "operator", CatalogUploadRequest{
		DocumentB64: req.DocumentB64, ManifestB64: req.ManifestB64, BundleB64: req.BundleB64,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Serial != "20261212100000" || res.Digest != catalogDigest(raw.Manifest) {
		t.Fatalf("result: %+v want sha256 of the manifest %s", res, catalogDigest(raw.Manifest))
	}
	// No reader at all (mode off): the endpoint is inert, and a wrong body
	// shape never reaches the store.
	if _, err = (&Service{}).UploadCatalog(t.Context(), "operator", CatalogUploadRequest{}); err == nil {
		t.Fatal("upload accepted with no reader")
	}
	if _, err = svc.UploadCatalog(t.Context(), "operator", CatalogUploadRequest{}); err == nil {
		t.Fatal("empty upload accepted")
	}
	var events []audit.AuditEvent
	if err := s.db.C("auditEvent").Find(t.Context(), nil, &events); err != nil {
		t.Fatal(err)
	}
	// The accepted upload: one SUCCESS event of the action. (The empty-body
	// refusal above adds one FAILURE event of the same action — finding 1 —
	// so the success count is what this asserts.)
	success := 0
	for _, e := range events {
		if e.Action == "template_catalog.uploaded" && e.Outcome == audit.OutcomeSuccess {
			success++
		}
		if e.Action == audit.ActionCreate && e.ResourceID == catalogRow && e.Outcome == audit.OutcomeFailure {
			t.Fatalf("the accepted upload audited a system refusal: %+v", e)
		}
	}
	if success != 1 {
		t.Fatalf("template_catalog.uploaded success events: %d", success)
	}
	_ = db
}
