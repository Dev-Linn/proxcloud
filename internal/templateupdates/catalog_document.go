package templateupdates

// Schema 1 of the VM catalog. Parsing checks the document, not its provenance:
// a parsed document alone must never authorize an import or change the last-good catalog.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const maxCatalogBytes = 256 << 10

// The family hardware caps every family declares today (family.go). A payload's template minimum
// is bounded by them, and templateHardware clamps whatever a family carries to its own caps.
const (
	maxCatalogVCPU   = 8
	maxCatalogMemMiB = 16384
)

var (
	catalogSlug          = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
	catalogPackage       = regexp.MustCompile(`^proxcloud-vm-[a-z0-9-]{1,64}$`)
	catalogID            = regexp.MustCompile(`^[a-z0-9._-]{1,32}$`)
	catalogReleaseID     = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)
	catalogUser          = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)
	catalogName          = regexp.MustCompile(`^[A-Za-z0-9 .()+-]{1,48}$`)
	catalogReason        = regexp.MustCompile(`^[A-Za-z0-9 .,:;()/+_'-]{1,200}$`)
	catalogAdvisory      = regexp.MustCompile(`^https://github\.com/mutex-solutions/proxcloud/[A-Za-z0-9._/#-]{1,300}$`)
	catalogCore          = regexp.MustCompile(`^(0|[1-9][0-9]{0,3})\.(0|[1-9][0-9]{0,3})\.(0|[1-9][0-9]{0,3})$`)
	portalVersionPattern = regexp.MustCompile(`^v?([0-9]+\.[0-9]+\.[0-9]+)(?:-[A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)*)?(?:\+[A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)*)?$`)
)

type catalogDocument struct {
	Serial string
	// Digest is the manifest digest of the verified bytes this document was
	// read from (set by catalogStore.verifyAndCheck), never the high-water mark.
	Digest         string
	GeneratedAt    time.Time
	Commit, RunRef string
	Entries        []catalogEntry
	Withdrawn      []catalogWithdrawal
}

type catalogEntry struct {
	Package, Slug, Family, Variant, DisplayName string
	Release                                     osRelease
	Rolling                                     bool
	DefaultUser                                 string
	MinVCPU, MinMemoryMiB, MinDiskGiB           int
	Stability, MinPortal                        string
	Deprecated                                  *catalogDeprecation
	Images                                      []catalogImage
	// TrustHash is computed from the checked fields for display only; the
	// approval that stores it is a later release.
	TrustHash string
}

type catalogDeprecation struct{ Since, Reason, Replacement string }
type catalogWithdrawal struct {
	Package  string `json:"package"`
	Digest   string `json:"digest"`
	Since    string `json:"since"`
	Reason   string `json:"reason"`
	Advisory string `json:"advisory,omitempty"`
}
type catalogImage struct {
	Tag, Digest, BuildVersion, KubernetesVersion     string
	ManifestSHA256, DiskSHA256, SourceCommit, RunRef string
	DiskBytes, VirtualSizeBytes                      int64
}

// Compare numeric cores only. A 0.15.2-rc.1 portal already has the 0.15.2 reader.
func portalMeetsMinimum(portal, minimum string) bool {
	parts := portalVersionPattern.FindStringSubmatch(portal)
	if parts == nil {
		return false
	}
	have, need := catalogCore.FindStringSubmatch(parts[1]), catalogCore.FindStringSubmatch(minimum)
	if have == nil || need == nil {
		return false
	}
	for i := 1; i <= 3; i++ {
		a, _ := strconv.Atoi(have[i])
		b, _ := strconv.Atoi(need[i])
		if a != b {
			return a > b
		}
	}
	return true
}

// A newer family or an unsupported declaration affects one line, not the
// other entries. Call this separately from the structural checks below.
func (e catalogEntry) unsupportedReason(portal string) string {
	if reason := familyMismatch(e.Family, e.Slug, e.Variant, e.Release, e.Rolling, e.DefaultUser); reason != "" {
		return reason
	}
	if !portalMeetsMinimum(portal, e.MinPortal) {
		return "needs_portal"
	}
	return ""
}

func catalogStamp(s string) (time.Time, bool) {
	t, err := time.Parse("20060102150405", s)
	return t, err == nil && t.Year() > 0 && buildRE.MatchString(s)
}

func catalogNotice(m map[string]any) bool {
	since, _ := strOf(m["since"])
	d, err := time.Parse(time.DateOnly, since)
	return err == nil && d.Year() > 0 && match(catalogReason, m["reason"])
}

func parseCatalogDocument(raw []byte) (*catalogDocument, error) {
	if len(raw) > maxCatalogBytes || !utf8.Valid(raw) {
		return nil, errors.New("invalid catalog size or encoding")
	}
	m, err := strictObject(raw)
	if err != nil || !keysExact(m, []string{"schema", "serial", "generated_at", "source", "entries", "withdrawn"}) {
		return nil, errors.New("invalid catalog object")
	}
	schema, _ := intOf(m["schema"])
	serial, _ := strOf(m["serial"])
	generated, ok := catalogStamp(serial)
	if schema != 1 || !ok || m["generated_at"] != generated.Format(time.RFC3339) {
		return nil, errors.New("invalid catalog schema or timestamp")
	}
	src, _ := m["source"].(map[string]any)
	if !keysExact(src, []string{"repository", "commit", "run_ref"}) || src["repository"] != "mutex-solutions/proxcloud" || !match(hex40RE, src["commit"]) || !match(runRefRE, src["run_ref"]) {
		return nil, errors.New("invalid catalog source")
	}
	doc := &catalogDocument{Serial: serial, GeneratedAt: generated, Commit: src["commit"].(string), RunRef: src["run_ref"].(string)}
	entries, _ := m["entries"].([]any)
	if len(entries) == 0 || len(entries) > 64 {
		return nil, errors.New("invalid catalog entry count")
	}
	for i, item := range entries {
		obj, _ := item.(map[string]any)
		e, err := parseCatalogEntry(obj)
		if err != nil {
			return nil, fmt.Errorf("catalog entry %d: %w", i, err)
		}
		if i > 0 && e.Package <= doc.Entries[i-1].Package {
			return nil, errors.New("catalog packages must be unique and sorted")
		}
		doc.Entries = append(doc.Entries, e)
	}
	withdrawn, ok := m["withdrawn"].([]any)
	if !ok || len(withdrawn) > 512 {
		return nil, errors.New("invalid catalog withdrawals")
	}
	seen := make(map[string]bool)
	for i, item := range withdrawn {
		w, _ := item.(map[string]any)
		pkg, _ := strOf(w["package"])
		digest, _ := strOf(w["digest"])
		advisory, _ := strOf(w["advisory"])
		_, hasAdvisory := w["advisory"]
		if !keysExact(w, []string{"package", "digest", "since", "reason"}, "advisory") || !catalogPackage.MatchString(pkg) || !digestRE.MatchString(digest) || seen[digest] || !catalogNotice(w) ||
			hasAdvisory && (!catalogAdvisory.MatchString(advisory) || strings.Contains(advisory, "..")) {
			return nil, fmt.Errorf("invalid catalog withdrawal %d", i)
		}
		seen[digest] = true
		doc.Withdrawn = append(doc.Withdrawn, catalogWithdrawal{pkg, digest, w["since"].(string), w["reason"].(string), advisory})
	}
	return doc, nil
}

// The producer hashes compact, sorted JSON. Reuse the checked objects to
// preserve explicit nulls and integer values, not the Go zero-value spellings.
func catalogTrustHash(m map[string]any) (string, error) {
	trusted := make(map[string]any)
	for _, k := range []string{"package", "slug", "family", "variant", "os_release", "default_user", "rolling", "min_resources"} {
		trusted[k] = m[k]
	}
	b, err := json.Marshal(trusted)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

func parseCatalogEntry(m map[string]any) (catalogEntry, error) {
	var e catalogEntry
	if !keysExact(m, []string{"package", "slug", "family", "variant", "display_name", "os_release", "rolling", "default_user", "min_resources", "stability", "min_portal", "deprecated", "images"}) {
		return e, errors.New("missing or unknown field")
	}
	e.Package, _ = strOf(m["package"])
	e.Slug, _ = strOf(m["slug"])
	e.Variant, _ = strOf(m["variant"])
	e.Family, _ = strOf(m["family"])
	pkg := "proxcloud-vm-" + e.Slug
	if e.Variant == "kubernetes" {
		pkg += "-k8s"
	}
	if !catalogPackage.MatchString(e.Package) || !catalogSlug.MatchString(e.Slug) || strings.HasSuffix(e.Slug, "-k8s") || pkg != e.Package || !catalogID.MatchString(e.Family) ||
		!slices.Contains([]string{"server", "desktop", "kubernetes"}, e.Variant) || (e.Variant == "desktop") != strings.HasSuffix(e.Slug, "-desktop") {
		return e, errors.New("invalid package, slug, family or variant")
	}
	e.DisplayName, _ = strOf(m["display_name"])
	e.DefaultUser, _ = strOf(m["default_user"])
	e.Stability, _ = strOf(m["stability"])
	e.MinPortal, _ = strOf(m["min_portal"])
	if !catalogName.MatchString(e.DisplayName) || !catalogUser.MatchString(e.DefaultUser) || (e.Stability != "stable" && e.Stability != "preview") || !catalogCore.MatchString(e.MinPortal) {
		return e, errors.New("invalid name, user, stability or portal minimum")
	}
	rel, _ := m["os_release"].(map[string]any)
	rolling, ok := m["rolling"].(bool)
	if !ok || !keysExact(rel, []string{"id", "version_id", "build_id"}) || !match(catalogID, rel["id"]) ||
		rel["version_id"] != nil && !match(catalogReleaseID, rel["version_id"]) || rel["build_id"] != nil && !match(catalogReleaseID, rel["build_id"]) {
		return e, errors.New("invalid os-release or rolling flag")
	}
	e.Rolling = rolling
	e.Release.ID, _ = strOf(rel["id"])
	e.Release.VersionID, _ = strOf(rel["version_id"])
	e.Release.BuildID, _ = strOf(rel["build_id"])
	r, _ := m["min_resources"].(map[string]any)
	cpu, _ := intOf(r["vcpu"])
	memory, _ := intOf(r["memory_mib"])
	disk, _ := intOf(r["disk_gib"])
	if !keysExact(r, []string{"vcpu", "memory_mib", "disk_gib"}) || cpu < 1 || cpu > 8 || memory < 512 || memory > 16384 || disk < 1 || disk > 100 {
		return e, errors.New("invalid resource minimum")
	}
	e.MinVCPU, e.MinMemoryMiB, e.MinDiskGiB = int(cpu), int(memory), int(disk)
	if m["deprecated"] != nil {
		d, _ := m["deprecated"].(map[string]any)
		if !keysExact(d, []string{"since", "reason", "replacement"}) || !catalogNotice(d) || d["replacement"] != nil && !match(catalogPackage, d["replacement"]) {
			return e, errors.New("invalid deprecation")
		}
		replacement, _ := strOf(d["replacement"])
		e.Deprecated = &catalogDeprecation{d["since"].(string), d["reason"].(string), replacement}
	}
	images, ok := m["images"].([]any)
	if !ok {
		return e, errors.New("expected image list")
	}
	seen, lines := make(map[string]bool), make(map[string]int)
	for i, item := range images {
		obj, _ := item.(map[string]any)
		image, err := parseCatalogImage(obj, e.Slug, e.Variant == "kubernetes", disk)
		if err != nil {
			return e, fmt.Errorf("image %d: %w", i, err)
		}
		lines[image.KubernetesVersion]++
		if seen[image.Digest] || lines[image.KubernetesVersion] > 5 {
			return e, errors.New("duplicate digest or too many images on line")
		}
		if i > 0 {
			prev := e.Images[i-1]
			if prev.BuildVersion < image.BuildVersion || prev.BuildVersion == image.BuildVersion && prev.Tag < image.Tag {
				return e, errors.New("images not newest first")
			}
		}
		seen[image.Digest] = true
		e.Images = append(e.Images, image)
	}
	hash, err := catalogTrustHash(m)
	e.TrustHash = hash
	return e, err
}

func parseCatalogImage(m map[string]any, slug string, kubernetes bool, minDiskGiB int64) (catalogImage, error) {
	var image catalogImage
	fields := []string{"tag", "digest", "build_version", "manifest_sha256", "disk_sha256", "disk_bytes", "virtual_size_bytes", "source_commit", "run_ref"}
	variant := "os"
	if kubernetes {
		variant = "kubernetes"
		fields = append(fields, "kubernetes_version")
		image.KubernetesVersion, _ = strOf(m["kubernetes_version"])
		if !k8sVersionRE.MatchString(image.KubernetesVersion) {
			return image, errors.New("invalid Kubernetes version")
		}
	}
	if !keysExact(m, fields) || !match(digestRE, m["digest"]) || !match(hex64RE, m["manifest_sha256"]) || !match(hex64RE, m["disk_sha256"]) || !match(hex40RE, m["source_commit"]) || !match(runRefRE, m["run_ref"]) {
		return image, errors.New("invalid image fields")
	}
	image.Tag, _ = strOf(m["tag"])
	image.BuildVersion, _ = strOf(m["build_version"])
	image.SourceCommit = m["source_commit"].(string)
	if _, ok := catalogStamp(image.BuildVersion); !ok || image.Tag != ImageTagFor(slug, variant, image.KubernetesVersion, image.BuildVersion, image.SourceCommit) {
		return image, errors.New("invalid build version or tag")
	}
	image.DiskBytes, _ = intOf(m["disk_bytes"])
	image.VirtualSizeBytes, _ = intOf(m["virtual_size_bytes"])
	if image.DiskBytes < 1 || image.DiskBytes >= MaxDiskBytes || image.VirtualSizeBytes < MinVirtualSizeBytes || image.VirtualSizeBytes > MaxVirtualSizeBytes || image.VirtualSizeBytes < minDiskGiB<<30 {
		return image, errors.New("invalid disk size")
	}
	image.Digest = m["digest"].(string)
	image.ManifestSHA256 = m["manifest_sha256"].(string)
	image.DiskSHA256 = m["disk_sha256"].(string)
	image.RunRef = m["run_ref"].(string)
	return image, nil
}
