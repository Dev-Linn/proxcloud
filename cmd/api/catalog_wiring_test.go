package main

import (
	"strings"
	"testing"

	"github.com/mutex-solutions/proxcloud/internal/config"
	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/audit"
	"github.com/mutex-solutions/proxcloud/internal/templateupdates"
)

// The environment of the VM catalog reaches the reader: every setting arrives in its own field, and a mirror host the
// reader refuses stops the start, which it can only do when the setting was handed over.
func TestTemplateCatalogConfig(t *testing.T) {
	digest := "sha256:" + strings.Repeat("a", 64)
	t.Setenv("PROXCLOUD_CONFIG_FILE", t.TempDir()+"/absent")
	t.Setenv("PROXCLOUD_TEMPLATE_UPDATES_CATALOG", "pinned")
	t.Setenv("PROXCLOUD_TEMPLATE_UPDATES_CATALOG_DIGEST", digest)
	load := func(registry string) *config.Config {
		t.Setenv("PROXCLOUD_TEMPLATE_UPDATES_CATALOG_REGISTRY", registry)
		cfg, err := config.Load()
		if err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	var events []audit.AuditEvent
	log := func(ev audit.AuditEvent) { events = append(events, ev) }
	pg := &pgdoc.DB{}
	got := templateCatalogConfig(load("mirror.internal:5000"), pg, log)
	if got.Mode != "pinned" || got.Digest != digest || got.Registry != "mirror.internal:5000" || got.DB != pg {
		t.Fatalf("reader config: %+v", got)
	}
	if r, err := templateupdates.NewCatalogReader(got); err != nil || r == nil {
		t.Fatalf("reader: %v %v", r, err)
	}
	if _, err := templateupdates.NewCatalogReader(templateCatalogConfig(load("https://mirror.internal"), pg, log)); err == nil {
		t.Fatal("a mirror with a scheme did not stop the start")
	}

	got.Audit(templateupdates.CatalogStatus{Refusal: "catalog_unreachable"})
	got.Audit(templateupdates.CatalogStatus{Refusal: "catalog_downgrade", Alert: "catalog_downgrade"})
	if len(events) != 2 || events[0].Outcome != audit.OutcomeFailure || events[0].ResourceType != "TEMPLATE_CATALOG" ||
		len(events[0].Changes) != 1 || events[0].Changes[0].NewValue != "catalog_unreachable" ||
		len(events[1].Changes) != 2 || events[1].Changes[1].Field != "alert" || events[1].Changes[1].NewValue != "catalog_downgrade" {
		t.Fatalf("refusal events: %+v", events)
	}
}
