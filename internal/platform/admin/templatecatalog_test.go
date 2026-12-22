package admin

// The approval routes of the signed VM catalog (docs/template-updates.md §2a):
// permission gate, strict bodies, and the fixed 409/503 the service answers
// when no catalog is wired.

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mutex-solutions/proxcloud/internal/templateupdates"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
)

func TestTemplateCatalogDecisionRoutes(t *testing.T) {
	const prefix = "/admin/template-updates/catalog/entries/proxcloud-vm-debian-14-desktop/"
	const serial = "20261212100000"
	op := &httpx.RequestContext{Sub: "operator", Issuer: "operator-realm"}
	tenant := &httpx.RequestContext{Sub: "tenant", Issuer: "tenant-realm"}
	for _, action := range []string{"approve", "reject", "reset"} {
		t.Run(action, func(t *testing.T) {
			h := &Handler{adminIssuer: "operator-realm"}
			r := tuRouter(h)
			path := prefix + action
			body := fmt.Sprintf(`{"serial":%q,"digest":"sha256:%s"`, serial, strings.Repeat("a", 64))
			if action == "reset" {
				body += `}`
			} else {
				body += `,"trustHash":"` + strings.Repeat("b", 64) + `"}`
			}
			if w := tuDo(r, "POST", path, body, tenant); w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), templateUpdatesManagePerm) {
				t.Fatalf("expected the manage permission: %d %s", w.Code, w.Body.String())
			}
			if w := tuDo(r, "POST", path, body, op); w.Code != http.StatusServiceUnavailable {
				t.Fatal(w.Code)
			}
			h.SetTemplateUpdates(&templateupdates.Service{})
			for _, invalid := range []string{"{}", body + `,"actor":"someone"}`, body + `,"action":"approve"}`, body + `,"package":"x"}`,
				body + `,"unknown":"` + strings.Repeat("x", 9000) + `"}`} {
				if w := tuDo(r, "POST", path, invalid, op); w.Code != http.StatusBadRequest {
					t.Errorf("bad body: %d %s", w.Code, w.Body.String())
				}
			}
			for _, rc := range []*httpx.RequestContext{op, {SigV4KeyID: "operator-key-id"}} {
				if w := tuDo(r, "POST", path, body, rc); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "catalog_disabled") {
					t.Errorf("disabled: %d %s", w.Code, w.Body.String())
				}
			}
		})
	}
}

func TestTemplateCatalogSerialResetRoute(t *testing.T) {
	const path = "/admin/template-updates/catalog/serial/reset"
	h := &Handler{adminIssuer: "operator-realm"}
	r := tuRouter(h)
	tenant := &httpx.RequestContext{Sub: "tenant", Issuer: "tenant-realm"}
	if w := tuDo(r, "POST", path, "{}", tenant); w.Code != http.StatusForbidden {
		t.Fatal(w.Code)
	}
	op := &httpx.RequestContext{Sub: "admin", Issuer: "operator-realm"}
	if w := tuDo(r, "POST", path, "{}", op); w.Code != http.StatusServiceUnavailable {
		t.Fatal(w.Code)
	}
	h.SetTemplateUpdates(&templateupdates.Service{})
	body := `{"highest":{"serial":"20261212110000","digest":"` + "sha256:" + strings.Repeat("a", 64) + `"},"confirmSerial":"20261212110000","digest":"` + "sha256:" + strings.Repeat("b", 64) + `","reason":"restore"}`
	for _, invalid := range []string{`{"actor":"someone"}`, `{"targetSerial":"20261212090000"}`, `{"highest":{"unknown":true}}`, body + " {}", body + `,"x":1}`} {
		if w := tuDo(r, "POST", path, invalid, op); w.Code != http.StatusBadRequest {
			t.Errorf("bad body: %d %s", w.Code, w.Body.String())
		}
	}
	if w := tuDo(r, "POST", path, body, op); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "catalog_disabled") {
		t.Fatal(w.Code, w.Body.String())
	}
}

func TestTemplateCatalogUploadRoute(t *testing.T) {
	const path = "/admin/template-updates/catalog/upload"
	h := &Handler{adminIssuer: "operator-realm"}
	r := tuRouter(h)
	tenant := &httpx.RequestContext{Sub: "tenant", Issuer: "tenant-realm"}
	if w := tuDo(r, "POST", path, "{}", tenant); w.Code != http.StatusForbidden {
		t.Fatal(w.Code)
	}
	op := &httpx.RequestContext{Sub: "admin", Issuer: "operator-realm"}
	if w := tuDo(r, "POST", path, "{}", op); w.Code != http.StatusServiceUnavailable {
		t.Fatal(w.Code)
	}
	h.SetTemplateUpdates(&templateupdates.Service{})
	// The body shape is checked before the site's catalog policy: a
	// well-formed request on a disabled site answers catalog_disabled.
	for _, invalid := range []string{`{"actor":"someone"}`, `{"catalog":1}`, `{"catalog":"eA=="} {}`, `{"catalog":"eA==","manifest":"eA==","bundle":"eA==","x":1}`,
		`{"catalog":"eA==","manifest":"eA==","bundle":"eA==","unknown":1}`} {
		if w := tuDo(r, "POST", path, invalid, op); w.Code != http.StatusBadRequest {
			t.Errorf("bad body: %d %s", w.Code, w.Body.String())
		}
	}
	// Past the strict-body bound the decoder fails closed too, with the same
	// 400: the bound exists for the real-size bodies, not instead of the shape
	// check (finding 7).
	if w := tuDo(r, "POST", path, `{"catalog":"`+strings.Repeat("A", 2*templateUpdatesCatalogUploadMaxBody)+`"}`, op); w.Code != http.StatusBadRequest {
		t.Errorf("oversized body: %d %s", w.Code, w.Body.String())
	}
	// The bound holds the three fields at their own limits as `base64` prints them (a line break
	// after every 76 characters), and not one byte more than it says.
	wrapped := func(n int) string {
		var b strings.Builder
		for enc := base64.StdEncoding.EncodeToString(make([]byte, n)); enc != ""; {
			k := min(76, len(enc))
			b.WriteString(enc[:k] + `\n`)
			enc = enc[k:]
		}
		return b.String()
	}
	full := `{"catalog":"` + wrapped(256<<10) + `","manifest":"` + wrapped(64<<10) + `","bundle":"` + wrapped(64<<10) + `"}`
	if w := tuDo(r, "POST", path, full, op); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "catalog_disabled") {
		t.Errorf("a body with every field at its limit (%d bytes): %d %s", len(full), w.Code, w.Body.String())
	}
	atBound := full + strings.Repeat(" ", templateUpdatesCatalogUploadMaxBody-len(full))
	if w := tuDo(r, "POST", path, atBound, op); w.Code != http.StatusConflict {
		t.Errorf("a body of exactly the bound: %d %s", w.Code, w.Body.String())
	}
	if w := tuDo(r, "POST", path, atBound+" ", op); w.Code != http.StatusBadRequest {
		t.Errorf("one byte over the bound: %d %s", w.Code, w.Body.String())
	}
	if w := tuDo(r, "POST", path, `{"catalog":"eA==","manifest":"eA=="}`, op); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "catalog_disabled") {
		t.Errorf("missing bundle on a disabled site: %d %s", w.Code, w.Body.String())
	}
	// A well-shaped body on a site with no catalog wired is refused inert.
	if w := tuDo(r, "POST", path, `{"catalog":"eHl6","manifest":"eHl6","bundle":"eHl6"}`, op); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "catalog_disabled") {
		t.Fatal(w.Code, w.Body.String())
	}
}

// The serial reset takes an uploaded target (air-gapped sites): the fields
// are part of the strict body and reach the service.
func TestTemplateCatalogSerialResetUploadFields(t *testing.T) {
	const path = "/admin/template-updates/catalog/serial/reset"
	h := &Handler{adminIssuer: "operator-realm"}
	r := tuRouter(h)
	h.SetTemplateUpdates(&templateupdates.Service{})
	op := &httpx.RequestContext{Sub: "admin", Issuer: "operator-realm"}
	body := `{"highest":{"serial":"20261212110000","digest":"` + "sha256:" + strings.Repeat("a", 64) + `"},"confirmSerial":"20261212110000","digest":"` + "sha256:" + strings.Repeat("b", 64) + `","reason":"restore","catalog":"eHl6","manifest":"eHl6","bundle":"eHl6"}`
	if w := tuDo(r, "POST", path, body, op); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "catalog_disabled") {
		t.Fatal(w.Code, w.Body.String())
	}
	// Finding 2: the uploaded target is the reason the route cannot keep the
	// 8 KiB strict body — the real-size fixture bodies (~23 KiB of base64,
	// the same fixtures the upload path is documented against) pass the
	// decoder and reach the service (a disabled site answers its code):
	// the two artifact fixtures as catalog+manifest (the pair a real target
	// is) and the bundle fixture alone as one oversized field.
	read := func(name string) string {
		raw, err := os.ReadFile(filepath.Join("..", "..", "templateupdates", "testdata", name))
		if err != nil {
			t.Fatal(err)
		}
		return base64.StdEncoding.EncodeToString(raw)
	}
	envelope := func(fields string) string {
		return `{"highest":{"serial":"20261212110000","digest":"` + "sha256:" + strings.Repeat("a", 64) + `"},"confirmSerial":"20261212110000","digest":"` + "sha256:" + strings.Repeat("b", 64) + `","reason":"restore",` + fields + `}`
	}
	for name, fields := range map[string]string{
		"catalog+manifest": fmt.Sprintf(`"catalog":%q,"manifest":%q,"bundle":%q`, read("catalog-v1.json"), read("catalog-export-example.oci.json"), read("catalog-export-example.oci.json")),
		"bundle":           fmt.Sprintf(`"catalog":"%s","manifest":%q,"bundle":%q`, "eA==", read("catalog-export-example.oci.json"), read("catalog-export-example.bundle.json")),
	} {
		if w := tuDo(r, "POST", path, envelope(fields), op); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "catalog_disabled") {
			t.Fatalf("%s: real-size uploaded target: %d %s", name, w.Code, w.Body.String())
		}
	}
	if w := tuDo(r, "POST", path, `{"catalog":"`+strings.Repeat("A", 2*templateUpdatesCatalogUploadMaxBody)+`"}`, op); w.Code != http.StatusBadRequest {
		t.Errorf("oversized body: %d %s", w.Code, w.Body.String())
	}
}
