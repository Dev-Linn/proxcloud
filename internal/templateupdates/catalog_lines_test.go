package templateupdates

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
)

type catalogLineRegistry struct {
	fakeRegistry
	listed  int
	reads   []string
	failure error
}

func (r *catalogLineRegistry) ListVersions(ctx context.Context, pkg string) ([]PackageVersion, error) {
	r.listed++
	return r.fakeRegistry.ListVersions(ctx, pkg)
}
func (r *catalogLineRegistry) GetManifest(ctx context.Context, pkg, digest string) (*Manifest, []byte, error) {
	r.reads = append(r.reads, digest)
	if r.failure != nil {
		return nil, nil, r.failure
	}
	return r.fakeRegistry.GetManifest(ctx, pkg, digest)
}

func lineExample(t *testing.T, r *catalogLineRegistry, fixture string) catalogEntry {
	t.Helper()
	raw, sums, disk := golden(t, fixture)
	m, err := ParseVMManifest(raw)
	if err != nil {
		t.Fatal(err)
	}
	entry, ok := builtinCatalogEntries()[m.Package()]
	if !ok {
		t.Fatal(m.Package())
	}
	outer := artifactManifest(raw, sums, disk, false)
	oci, err := json.Marshal(outer)
	if err != nil {
		t.Fatal(err)
	}
	digest := catalogDigest(oci)
	r.add(m.Package(), digest, "2026-12-01T00:00:00Z", m.ImageTag, outer, raw, sums)
	entry.MinPortal = "0.15.2"
	entry.Images = []catalogImage{{Tag: m.ImageTag, Digest: digest, BuildVersion: m.BuildVersion, KubernetesVersion: m.KubernetesVersion, ManifestSHA256: fmt.Sprintf("%x", sha256.Sum256(raw)), DiskSHA256: m.Disk.SHA256, DiskBytes: m.Disk.Bytes, VirtualSizeBytes: m.Disk.VirtualSizeBytes, SourceCommit: m.SourceCommit, RunRef: catalogRepoURL + "/actions/runs/123"}}
	return entry
}

func TestCatalogBuiltinsAndUnsupported(t *testing.T) {
	doc, err := parseCatalogDocument(catalogFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	orig := doc.Entries[0]
	doc.Entries[0].DefaultUser = "different"
	doc.Entries[0].MinVCPU = 8
	doc.Entries[1].MinPortal = "0.16.0"
	other := catalogEntry{Package: "proxcloud-vm-debian-14", Slug: "debian-14", Family: "debian", Variant: "server", Release: osRelease{ID: "debian", VersionID: "14"}, DefaultUser: "debian", MinPortal: "0.15.2"}
	unknown := other
	unknown.Package = "proxcloud-vm-fedora-41"
	unknown.Slug = "fedora-41"
	unknown.Family = "fedora"
	doc.Entries = append(doc.Entries, other, unknown)
	plans := catalogLinePlans(doc, "0.15.2-dev")
	if len(plans) != len(VMPackages)+2 {
		t.Fatal(len(plans))
	}
	for i, p := range plans {
		if i > 0 && plans[i-1].entry.Package >= p.entry.Package {
			t.Fatal("not sorted or duplicated")
		}
		switch p.entry.Package {
		case orig.Package:
			if p.state != "builtin" || p.reason != "conflicts_with_builtin" || p.entry.DefaultUser != orig.DefaultUser || p.entry.MinVCPU != templateVCPU || len(p.entry.Images) != 1 {
				t.Fatal(p)
			}
		case doc.Entries[1].Package:
			if p.state != "unsupported" || p.reason != "needs_portal" {
				t.Fatal(p)
			}
		case other.Package:
			if p.state != "new" || p.reason != "" {
				t.Fatal(p)
			}
		case unknown.Package:
			if p.state != "unsupported" || p.reason != "unknown_family" {
				t.Fatal(p)
			}
		default:
			if p.state != "builtin" || p.reason != "" {
				t.Fatal(p)
			}
		}
	}
	if doc.Entries[0].DefaultUser != "different" {
		t.Fatal("mutated signed document")
	}
}

func TestCatalogVMDiscoveryByDigest(t *testing.T) {
	reg := &catalogLineRegistry{}
	server := lineExample(t, reg, "os")
	kube := lineExample(t, reg, "k8s")
	rolling := lineExample(t, reg, "cachyos")
	sel := catalogSelection{document: &catalogDocument{Entries: []catalogEntry{server, kube, rolling}}}
	rows, err := sel.discoverVM(t.Context(), reg, "0.15.2-dev")
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 3 || reg.listed != 0 || len(reg.reads) != 3 {
		t.Fatalf("%d rows, %d listings, reads %v", len(rows), reg.listed, reg.reads)
	}
	for i, want := range []string{"cachyos/os", "debian-13/os", "ubuntu-2604/kubernetes/1.35.10"} {
		r := rows[i]
		if r.Line != want || r.Latest == nil || len(r.Skipped) > 0 || r.Latest.CreatedAt.IsZero() {
			t.Fatal(r)
		}
	}
	// No verified catalog means the original built-in path, not a
	// synthetic catalog made from old or unverified records.
	fallback := catalogSelection{source: "builtin"}
	rows, err = fallback.discoverVM(t.Context(), reg, "0.15.2-dev")
	if err != nil || len(rows) != 3 || reg.listed != len(VMPackages) {
		t.Fatalf("fallback %v, %d rows, %d lists", err, len(rows), reg.listed)
	}
}

func TestCatalogImageBinding(t *testing.T) {
	for name, change := range map[string]func(*catalogImage){
		"manifest":      func(i *catalogImage) { i.ManifestSHA256 = strings.Repeat("a", 64) },
		"disk":          func(i *catalogImage) { i.DiskSHA256 = strings.Repeat("b", 64) },
		"disk bytes":    func(i *catalogImage) { i.DiskBytes++ },
		"virtual bytes": func(i *catalogImage) { i.VirtualSizeBytes++ },
		"run":           func(i *catalogImage) { i.RunRef = catalogRepoURL + "/actions/runs/456" },
		"source":        func(i *catalogImage) { i.SourceCommit = i.SourceCommit[:12] + strings.Repeat("d", 28) },
		"build":         func(i *catalogImage) { i.BuildVersion = "20261211093000" },
	} {
		t.Run(name, func(t *testing.T) {
			reg := &catalogLineRegistry{}
			e := lineExample(t, reg, "os")
			change(&e.Images[0])
			s := catalogSelection{document: &catalogDocument{Entries: []catalogEntry{e}}}
			rows, err := s.discoverVM(t.Context(), reg, "0.15.2")
			if err != nil || len(rows) != 1 || rows[0].Latest != nil || len(rows[0].Skipped) != 1 || rows[0].Skipped[0].Reason != "catalog_mismatch" || reg.listed != 0 {
				t.Fatalf("rows=%+v err=%v lists=%d", rows, err, reg.listed)
			}
		})
	}
}

func TestCatalogSkipWithdrawnAndInvalid(t *testing.T) {
	reg := &catalogLineRegistry{}
	e := lineExample(t, reg, "os")
	valid := e.Images[0]
	withdrawn, bad := valid, valid
	withdrawn.Digest = dg('b')
	bad.Digest = dg('c')
	e.Images = []catalogImage{withdrawn, bad, valid}
	s := catalogSelection{document: &catalogDocument{Entries: []catalogEntry{e}, Withdrawn: []catalogWithdrawal{{Digest: withdrawn.Digest}}}}
	rows, err := s.discoverVM(t.Context(), reg, "0.15.2")
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Latest == nil || rows[0].Latest.Digest != valid.Digest || len(rows[0].Skipped) != 2 || rows[0].Skipped[0].Reason != "digest_withdrawn_upstream" || !slices.Equal(reg.reads, []string{bad.Digest, valid.Digest}) || reg.listed != 0 {
		t.Fatalf("rows=%+v reads=%v", rows, reg.reads)
	}
}

func TestCatalogNoImplicitOffers(t *testing.T) {
	reg := &catalogLineRegistry{}
	e := lineExample(t, reg, "os")
	e.MinPortal = "0.16.0"
	newOS := e
	newOS.Slug = "debian-14"
	newOS.Package = "proxcloud-vm-debian-14"
	newOS.Release.VersionID = "14"
	newOS.MinPortal = "0.15.2"
	newOS.Images = slices.Clone(e.Images)
	newOS.Images[0].Tag = strings.Replace(e.Images[0].Tag, "debian-13", "debian-14", 1)
	s := catalogSelection{document: &catalogDocument{Entries: []catalogEntry{e, newOS}}}
	rows, err := s.discoverVM(t.Context(), reg, "0.15.2")
	if err != nil || len(rows) != 0 || len(reg.reads) != 0 || reg.listed != 0 {
		t.Fatalf("rows=%+v reads=%v lists=%d err=%v", rows, reg.reads, reg.listed, err)
	}
}

func TestCatalogRateLimitAndCancellation(t *testing.T) {
	reg := &catalogLineRegistry{failure: &RateLimitError{}}
	s := catalogSelection{document: &catalogDocument{Entries: []catalogEntry{lineExample(t, reg, "os")}}}
	if _, err := s.discoverVM(t.Context(), reg, "0.15.2"); !errors.Is(err, reg.failure) {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := s.discoverVM(ctx, reg, "0.15.2"); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
