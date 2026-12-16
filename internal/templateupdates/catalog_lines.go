package templateupdates

import (
	"context"
	"errors"
	"sort"
	"strings"
)

// Structural support alone never approves a family member the portal does not
// compile in: a plan is offered only in the builtin and approved states.
type catalogLinePlan struct {
	entry  catalogEntry
	state  string
	reason string
}

func builtinCatalogEntries() map[string]catalogEntry {
	out := make(map[string]catalogEntry, len(VMPackages))
	for _, pkg := range VMPackages {
		slug := strings.TrimPrefix(pkg, "proxcloud-vm-")
		variant, disk, stability := "server", 5, "stable"
		if strings.HasSuffix(slug, "-k8s") {
			slug = strings.TrimSuffix(slug, "-k8s")
			variant, disk = "kubernetes", 8
		} else if strings.HasSuffix(slug, "-desktop") {
			variant, stability = "desktop", "preview"
			if strings.HasPrefix(slug, "ubuntu-") {
				disk = 20
			}
		}
		f := familyOf(slug)
		rel := f.release(slug)
		if rel.rolling() {
			stability = "preview"
		}
		out[pkg] = catalogEntry{Package: pkg, Slug: slug, Family: f.name, Variant: variant, DisplayName: slug,
			Release: rel, Rolling: rel.rolling(), DefaultUser: f.defaultUser, MinVCPU: templateVCPU,
			MinMemoryMiB: templateMemoryMiB, MinDiskGiB: disk, Stability: stability}
	}
	return out
}

// Never let catalog presentation fields change the identity or hardware of
// a built-in. Keep missing built-ins in the inventory with no offered digest.
func catalogLinePlans(doc *catalogDocument, portal string) []catalogLinePlan {
	builtins := builtinCatalogEntries()
	plans := make([]catalogLinePlan, 0, len(doc.Entries)+len(builtins))
	for _, entry := range doc.Entries {
		plan := catalogLinePlan{entry: entry, state: "new"}
		if builtin, ok := builtins[entry.Package]; ok {
			delete(builtins, entry.Package)
			plan.state = "builtin"
			if entry.Family != builtin.Family || entry.Slug != builtin.Slug || entry.Variant != builtin.Variant ||
				entry.Release != builtin.Release || entry.DefaultUser != builtin.DefaultUser || entry.Rolling != builtin.Rolling ||
				entry.MinVCPU != builtin.MinVCPU || entry.MinMemoryMiB != builtin.MinMemoryMiB || entry.MinDiskGiB != builtin.MinDiskGiB {
				plan.reason = "conflicts_with_builtin"
			}
			builtin.Images = entry.Images
			builtin.DisplayName = entry.DisplayName
			builtin.Stability = entry.Stability
			builtin.Deprecated = entry.Deprecated
			builtin.MinPortal = entry.MinPortal
			// Display only: the verified line's own trust hash, like the
			// other presentation fields carried from the document.
			builtin.TrustHash = entry.TrustHash
			plan.entry = builtin
		}
		if reason := plan.entry.unsupportedReason(portal); reason != "" {
			plan.state, plan.reason = "unsupported", reason
		}
		plans = append(plans, plan)
	}
	for _, builtin := range builtins {
		plans = append(plans, catalogLinePlan{entry: builtin, state: "builtin"})
	}
	sort.Slice(plans, func(i, j int) bool { return plans[i].entry.Package < plans[j].entry.Package })
	return plans
}

func catalogImageMatches(e catalogEntry, img catalogImage, v *VerifiedVM) bool {
	m := v.Manifest
	return v.Package == e.Package && m.OS == e.Slug && m.Package() == e.Package && m.ImageTag == img.Tag &&
		v.Digest == img.Digest && v.ManifestSHA == img.ManifestSHA256 && v.DiskDigest == "sha256:"+img.DiskSHA256 &&
		v.DiskBytes == img.DiskBytes && m.Disk.VirtualSizeBytes == img.VirtualSizeBytes && m.Disk.VirtualSizeBytes >= int64(e.MinDiskGiB)<<30 &&
		m.BuildVersion == img.BuildVersion && m.SourceCommit == img.SourceCommit && m.exportRunRef == img.RunRef && m.KubernetesVersion == img.KubernetesVersion
}

// Consume only a verified selection from CatalogReader. The registry still
// validates each manifest and its small layers by digest. Do not list tags
// when a catalog exists, even if none of its images passes verification.
// Offered lines: the built-in entries and the ones an operator approved (the
// decisions of the same verified snapshot, design 7).
func (s catalogSelection) discoverVM(ctx context.Context, reg Registry, portal string) ([]VMLine, error) {
	if s.document == nil {
		return DiscoverVM(ctx, reg)
	}
	// With a store (the reader always carries one) the decisions of the same
	// verified snapshot are applied and approved entries are offered too; a
	// selection built without one (a test, or a caller with no database)
	// offers the built-in plans alone.
	plans := catalogLinePlans(s.document, portal)
	if s.store.db != nil {
		items, _, err := s.store.inventory(ctx, portal)
		if err != nil {
			return nil, err
		}
		plans = plans[:0]
		for _, item := range items {
			plans = append(plans, item.catalogLinePlan)
		}
	}
	return discoverCatalogLines(ctx, reg, s.document, plans)
}

func discoverCatalogLines(ctx context.Context, reg Registry, doc *catalogDocument, plans []catalogLinePlan) ([]VMLine, error) {
	withdrawn := make(map[string]bool, len(doc.Withdrawn))
	for _, w := range doc.Withdrawn {
		withdrawn[w.Digest] = true
	}
	lines := make(map[string]*VMLine)
	for _, plan := range plans {
		if plan.state != stateBuiltin && plan.state != stateApproved {
			continue
		}
		e := plan.entry
		for _, img := range e.Images {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			info, ok := ParseTag(img.Tag)
			if !ok || info.OS != e.Slug || (info.Variant == "kubernetes") != (e.Variant == "kubernetes") || info.KubernetesVersion != img.KubernetesVersion {
				continue
			}
			line := info.Line()
			row := lines[line]
			if row == nil {
				row = &VMLine{Line: line, Package: e.Package, CatalogFamily: e.Family, CatalogDisplayName: e.DisplayName,
					OS: e.Slug, Variant: info.Variant, KubernetesVersion: info.KubernetesVersion, Installed: []InstalledVM{}}
				lines[line] = row
			}
			if row.Latest != nil {
				continue
			}
			skip := func(reason string) {
				row.Skipped = append(row.Skipped, SkippedTag{Tag: img.Tag, Digest: img.Digest, Reason: reason})
			}
			if withdrawn[img.Digest] {
				skip("digest_withdrawn_upstream")
				continue
			}
			built, valid := catalogStamp(info.BuildVersion)
			if !valid {
				skip("catalog_mismatch")
				continue
			}
			// The signed catalog contains the image build time, not the
			// time at which the package first appeared in GitHub's API.
			c := Candidate{Package: e.Package, Tag: img.Tag, Digest: img.Digest, Info: info, CreatedAt: built}
			v, err := VerifyVM(ctx, reg, c)
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			var rate *RateLimitError
			if errors.As(err, &rate) {
				return nil, err
			}
			if err != nil {
				skip(shortReason(err))
				continue
			}
			if !catalogImageMatches(e, img, v) {
				skip("catalog_mismatch")
				continue
			}
			row.Latest = v
		}
	}
	out := make([]VMLine, 0, len(lines))
	for _, line := range lines {
		out = append(out, *line)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Line < out[j].Line })
	return out, nil
}
