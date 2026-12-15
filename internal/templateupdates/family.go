package templateupdates

// family.go — the OS families the portal has code for. A family owns what a VM image of it may be: the slug grammar,
// the os-release the smoke test expects (rolling included), the login user, whether a Kubernetes node image exists,
// the upstream URL grammar of the contract's provenance and the template's hardware caps. The built-in lines are data
// of their family; a catalog (docs/template-updates.md) can only choose among these families, never add one.

import (
	"regexp"
	"strings"
)

// The template hardware every family starts from (the pipeline's shape: images/build.py, pve.ImportImage).
const (
	templateVCPU      = 2
	templateMemoryMiB = 2048
)

// osRelease is what a guest's /etc/os-release must say; "" is a key the guest must not have (a rolling release has
// no VERSION_ID, a versioned one no BUILD_ID to check).
type osRelease struct{ ID, VersionID, BuildID string }

// rolling tells a rolling release: it has no VERSION_ID.
func (r osRelease) rolling() bool { return r.VersionID == "" }

type family struct {
	name        string
	slug        *regexp.Regexp         // the slugs of the family
	release     func(string) osRelease // the os-release of a slug that matches slug
	defaultUser string                 // the login user the sanitizer kept (pve.DefaultUserOf)
	kubernetes  bool                   // a Kubernetes node image of a server slug (never of a -desktop one)
	upstreamURL *regexp.Regexp         // provenance.upstream_url of the contract
	maxVCPU     int
	maxMemMiB   int
	builtin     []string // the slugs compiled in, in discovery order
	builtinK8s  []string // the slugs whose Kubernetes package is compiled in
}

// families are the families compiled into this portal. Built-in slugs identify
// packages to check, not evidence that an image has been published.
var families = []*family{
	{
		name: "ubuntu",
		slug: regexp.MustCompile(`^ubuntu-[0-9]{2}(?:04|10)(?:-desktop)?$`),
		release: func(slug string) osRelease {
			v := slug[len("ubuntu-") : len("ubuntu-")+4]
			return osRelease{ID: "ubuntu", VersionID: v[:2] + "." + v[2:]}
		},
		defaultUser: "ubuntu",
		kubernetes:  true,
		upstreamURL: regexp.MustCompile(`^https://(?:cloud-images\.ubuntu\.com|releases\.ubuntu\.com)/[A-Za-z0-9._/-]+$`),
		maxVCPU:     8, maxMemMiB: 16384,
		builtin:    []string{"ubuntu-2404", "ubuntu-2604", "ubuntu-2404-desktop", "ubuntu-2604-desktop"},
		builtinK8s: []string{"ubuntu-2604"},
	},
	{
		name: "debian",
		slug: regexp.MustCompile(`^debian-[1-9][0-9]?(?:-desktop)?$`),
		release: func(slug string) osRelease {
			v, _, _ := strings.Cut(strings.TrimPrefix(slug, "debian-"), "-")
			return osRelease{ID: "debian", VersionID: v}
		},
		defaultUser: "debian",
		upstreamURL: regexp.MustCompile(`^https://cloud\.debian\.org/[A-Za-z0-9._/-]+$`),
		maxVCPU:     8, maxMemMiB: 16384,
		builtin: []string{"debian-12", "debian-13", "debian-13-desktop"},
	},
	{
		name:        "cachyos",
		slug:        regexp.MustCompile(`^cachyos(?:-desktop)?$`),
		release:     func(string) osRelease { return osRelease{ID: "cachyos", BuildID: "rolling"} },
		defaultUser: "cachyos",
		upstreamURL: regexp.MustCompile(`^https://github\.com/CachyOS/Server-Edition/releases/download/[A-Za-z0-9._/-]+$`),
		maxVCPU:     8, maxMemMiB: 16384,
		builtin: []string{"cachyos", "cachyos-desktop"},
	},
}

// familyOf is the family whose slug grammar slug matches, nil for none (the patterns do not overlap).
func familyOf(slug string) *family {
	for _, f := range families {
		if f.slug.MatchString(slug) {
			return f
		}
	}
	return nil
}

// kubernetesOn tells whether slug, a member of f, may have a Kubernetes node image.
func (f *family) kubernetesOn(slug string) bool {
	return f.kubernetes && !strings.HasSuffix(slug, "-desktop")
}

// templateHardware is the template's vCPU count and memory: the default raised to an entry's minimum, clamped to the
// family's caps. A built-in line has no minimum (0, 0) and keeps 2 vCPU / 2048 MiB.
func (f *family) templateHardware(minVCPU, minMemMiB int) (vcpu, memMiB int) {
	return min(max(templateVCPU, minVCPU), f.maxVCPU), min(max(templateMemoryMiB, minMemMiB), f.maxMemMiB)
}

// builtinLines derives the compiled-in OS slugs and packages from the family table.
func builtinLines() (oses, packages []string) {
	var k8s []string
	for _, f := range families {
		oses = append(oses, f.builtin...)
		for _, s := range f.builtinK8s {
			k8s = append(k8s, "proxcloud-vm-"+s+"-k8s")
		}
	}
	for _, s := range oses {
		packages = append(packages, "proxcloud-vm-"+s)
	}
	return oses, append(packages, k8s...)
}

// The reasons an entry is not of the family it names (design: unsupported catalog entries).
const (
	reasonUnknownFamily     = "unknown_family"
	reasonSlugNotInFamily   = "slug_not_in_family"
	reasonKubernetesRefused = "kubernetes_not_in_family"
	reasonOSReleaseMismatch = "os_release_mismatch"
	reasonRollingMismatch   = "rolling_mismatch"
	reasonDefaultUser       = "default_user_mismatch"
)

// familyMismatch is "" when what an entry declares equals what the family named derives from its slug, else the
// reason. The entry declares; the family's code decides.
func familyMismatch(name, slug, variant string, rel osRelease, rolling bool, user string) string {
	var f *family
	for _, c := range families {
		if c.name == name {
			f = c
		}
	}
	switch {
	case f == nil:
		return reasonUnknownFamily
	case !f.slug.MatchString(slug):
		return reasonSlugNotInFamily
	case variant == "kubernetes" && !f.kubernetesOn(slug):
		return reasonKubernetesRefused
	case rel != f.release(slug):
		return reasonOSReleaseMismatch
	case rolling != f.release(slug).rolling():
		return reasonRollingMismatch
	case user != f.defaultUser:
		return reasonDefaultUser
	}
	return ""
}
