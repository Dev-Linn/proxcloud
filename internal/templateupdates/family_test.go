package templateupdates

import (
	"encoding/json"
	"regexp"
	"slices"
	"testing"

	"github.com/mutex-solutions/proxcloud/internal/cloud/pve"
)

// Each desktop has its own package. Only the Ubuntu server has a Kubernetes line.
func TestBuiltinLinesAreTheFixedList(t *testing.T) {
	oses := []string{"ubuntu-2404", "ubuntu-2604", "ubuntu-2404-desktop", "ubuntu-2604-desktop",
		"debian-12", "debian-13", "debian-13-desktop", "cachyos", "cachyos-desktop"}
	packages := []string{"proxcloud-vm-ubuntu-2404", "proxcloud-vm-ubuntu-2604", "proxcloud-vm-ubuntu-2404-desktop",
		"proxcloud-vm-ubuntu-2604-desktop", "proxcloud-vm-debian-12", "proxcloud-vm-debian-13",
		"proxcloud-vm-debian-13-desktop", "proxcloud-vm-cachyos", "proxcloud-vm-cachyos-desktop", "proxcloud-vm-ubuntu-2604-k8s"}
	if !slices.Equal(VMOSes, oses) || !slices.Equal(VMPackages, packages) {
		t.Fatalf("oses %v packages %v", VMOSes, VMPackages)
	}
	for _, f := range families {
		for _, s := range append(append([]string{}, f.builtin...), f.builtinK8s...) {
			if familyOf(s) != f {
				t.Fatalf("built-in %s is not a slug of %s", s, f.name)
			}
		}
		for _, s := range f.builtinK8s {
			if !f.kubernetesOn(s) {
				t.Fatalf("built-in Kubernetes line on %s", s)
			}
		}
	}
}

func TestFamilySlugs(t *testing.T) {
	for slug, want := range map[string]string{
		"ubuntu-2404": "ubuntu", "ubuntu-2610": "ubuntu", "ubuntu-2804": "ubuntu", "ubuntu-2404-desktop": "ubuntu",
		"debian-12": "debian", "debian-14": "debian", "debian-9": "debian", "debian-13-desktop": "debian",
		"cachyos": "cachyos", "cachyos-desktop": "cachyos",
		// neighbours
		"ubuntu-2405": "", "ubuntu-24041": "", "ubuntu-2404-server": "", "ubuntu-2404-desktop-k8s": "",
		"debian-13-desktopx": "", "debian-0": "", "debian-013": "", "debian-100": "", "debian": "",
		"cachyos-server": "", "cachyos-2026": "", "cachyosdesktop": "", "fedora-41": "", "": "",
	} {
		got := ""
		if f := familyOf(slug); f != nil {
			got = f.name
		}
		if got != want {
			t.Errorf("%q: family %q, want %q", slug, got, want)
		}
	}
}

// The login user of every family is the one the tenant side derives from the slug, and the one the sanitizer kept.
func TestFamilyDefaultUserIsTheTenantSides(t *testing.T) {
	for _, slug := range []string{"ubuntu-2404", "ubuntu-2804-desktop", "debian-14", "debian-13-desktop", "cachyos", "cachyos-desktop"} {
		if f := familyOf(slug); f == nil || f.defaultUser != pve.DefaultUserOf(slug) {
			t.Fatalf("%s: family user differs from pve.DefaultUserOf %q", slug, pve.DefaultUserOf(slug))
		}
	}
}

func TestFamilyOSRelease(t *testing.T) {
	for slug, want := range map[string][3]string{
		"ubuntu-2804": {"ubuntu", "28.04"}, "ubuntu-2610": {"ubuntu", "26.10"}, "ubuntu-2404-desktop": {"ubuntu", "24.04"},
		"debian-14": {"debian", "14"}, "debian-13-desktop": {"debian", "13"},
		"cachyos": {"cachyos", "", "rolling"}, "cachyos-desktop": {"cachyos", "", "rolling"},
	} {
		if id, v, b := expectedOS(slug); [3]string{id, v, b} != want {
			t.Errorf("%s: %q %q %q", slug, id, v, b)
		}
	}
}

func TestFamilyMismatchReasons(t *testing.T) {
	ubuntu := osRelease{ID: "ubuntu", VersionID: "28.04"}
	cachy := osRelease{ID: "cachyos", BuildID: "rolling"}
	cases := []struct {
		name, family, slug, variant string
		rel                         osRelease
		rolling                     bool
		user, want                  string
	}{
		{"ubuntu member", "ubuntu", "ubuntu-2804", "server", ubuntu, false, "ubuntu", ""},
		{"ubuntu kubernetes", "ubuntu", "ubuntu-2804", "kubernetes", ubuntu, false, "ubuntu", ""},
		{"debian desktop", "debian", "debian-14-desktop", "desktop", osRelease{ID: "debian", VersionID: "14"}, false, "debian", ""},
		{"cachyos rolling", "cachyos", "cachyos", "server", cachy, true, "cachyos", ""},
		{"unknown family", "fedora", "fedora-41", "server", osRelease{ID: "fedora", VersionID: "41"}, false, "fedora", reasonUnknownFamily},
		{"slug of another family", "ubuntu", "debian-14", "server", ubuntu, false, "ubuntu", reasonSlugNotInFamily},
		{"neighbour slug", "cachyos", "cachyos-server", "server", cachy, true, "cachyos", reasonSlugNotInFamily},
		{"kubernetes on debian", "debian", "debian-14", "kubernetes", osRelease{ID: "debian", VersionID: "14"}, false, "debian", reasonKubernetesRefused},
		{"kubernetes on cachyos", "cachyos", "cachyos", "kubernetes", cachy, true, "cachyos", reasonKubernetesRefused},
		{"kubernetes on a desktop", "ubuntu", "ubuntu-2804-desktop", "kubernetes", ubuntu, false, "ubuntu", reasonKubernetesRefused},
		{"version of another slug", "ubuntu", "ubuntu-2804", "server", osRelease{ID: "ubuntu", VersionID: "26.04"}, false, "ubuntu", reasonOSReleaseMismatch},
		{"another id", "ubuntu", "ubuntu-2804", "server", osRelease{ID: "debian", VersionID: "28.04"}, false, "ubuntu", reasonOSReleaseMismatch},
		{"build id on a versioned os", "ubuntu", "ubuntu-2804", "server", osRelease{ID: "ubuntu", VersionID: "28.04", BuildID: "rolling"}, false, "ubuntu", reasonOSReleaseMismatch},
		{"version on a rolling os", "cachyos", "cachyos", "server", osRelease{ID: "cachyos", VersionID: "2026", BuildID: "rolling"}, true, "cachyos", reasonOSReleaseMismatch},
		{"rolling on a versioned os", "ubuntu", "ubuntu-2804", "server", ubuntu, true, "ubuntu", reasonRollingMismatch},
		{"not rolling on cachyos", "cachyos", "cachyos", "server", cachy, false, "cachyos", reasonRollingMismatch},
		{"another login user", "debian", "debian-14", "server", osRelease{ID: "debian", VersionID: "14"}, false, "root", reasonDefaultUser},
	}
	for _, c := range cases {
		if got := familyMismatch(c.family, c.slug, c.variant, c.rel, c.rolling, c.user); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

func TestFamilyUpstreamURL(t *testing.T) {
	for slug, ok := range map[string]map[string]bool{
		"ubuntu-2804": {"https://cloud-images.ubuntu.com/x.img": true, "https://releases.ubuntu.com/x.iso": true, "https://cloud.debian.org/x": false},
		"debian-14":   {"https://cloud.debian.org/images/x.qcow2": true, "https://cloud-images.ubuntu.com/x.img": false},
		"cachyos":     {"https://github.com/CachyOS/Server-Edition/releases/download/x.qcow2": true, "https://github.com/CachyOS/other/releases/download/x": false},
	} {
		for u, want := range ok {
			if familyOf(slug).upstreamURL.MatchString(u) != want {
				t.Errorf("%s %s: want %v", slug, u, want)
			}
		}
	}
}

// Built-in lines keep the pipeline's 2 vCPU / 2048 MiB; a minimum raises it, the family caps bound it.
func TestFamilyTemplateHardware(t *testing.T) {
	for _, f := range families {
		for _, c := range [][4]int{{0, 0, 2, 2048}, {1, 512, 2, 2048}, {4, 4096, 4, 4096}, {8, 16384, 8, 16384}, {64, 1 << 20, 8, 16384}} {
			if v, m := f.templateHardware(c[0], c[1]); v != c[2] || m != c[3] {
				t.Fatalf("%s %v: %d %d", f.name, c, v, m)
			}
		}
	}
}

// Generic ParseTag: every tag the fixed list parsed parses to the same TagInfo, new members of a family parse, and a
// tag whose slug is of no family, or whose Kubernetes line the family has not, does not.
func TestParseTagIsFamilyDriven(t *testing.T) {
	for tag, want := range map[string]TagInfo{
		"ubuntu-2404-os-20261101000000-aaaaaaaaaaaa":          {OS: "ubuntu-2404", Variant: "os", BuildVersion: "20261101000000", SourcePrefix: "aaaaaaaaaaaa"},
		"ubuntu-2604-k8s-1.35.10-20261112010203-cccccccccccc": {OS: "ubuntu-2604", Variant: "kubernetes", KubernetesVersion: "1.35.10", BuildVersion: "20261112010203", SourcePrefix: "cccccccccccc"},
		"debian-12-os-20261101000000-aaaaaaaaaaaa":            {OS: "debian-12", Variant: "os", BuildVersion: "20261101000000", SourcePrefix: "aaaaaaaaaaaa"},
		"debian-13-desktop-os-20261207000000-aaaaaaaaaaaa":    {OS: "debian-13-desktop", Variant: "os", BuildVersion: "20261207000000", SourcePrefix: "aaaaaaaaaaaa"},
		"cachyos-desktop-os-20261207000000-aaaaaaaaaaaa":      {OS: "cachyos-desktop", Variant: "os", BuildVersion: "20261207000000", SourcePrefix: "aaaaaaaaaaaa"},
		"ubuntu-2804-os-20281101000000-0123456789ab":          {OS: "ubuntu-2804", Variant: "os", BuildVersion: "20281101000000", SourcePrefix: "0123456789ab"},
		"ubuntu-2804-k8s-1.40.0-20281101000000-0123456789ab":  {OS: "ubuntu-2804", Variant: "kubernetes", KubernetesVersion: "1.40.0", BuildVersion: "20281101000000", SourcePrefix: "0123456789ab"},
		"ubuntu-2404-desktop-os-20261101000000-aaaaaaaaaaaa":  {OS: "ubuntu-2404-desktop", Variant: "os", BuildVersion: "20261101000000", SourcePrefix: "aaaaaaaaaaaa"},
		"debian-14-desktop-os-20271101000000-aaaaaaaaaaaa":    {OS: "debian-14-desktop", Variant: "os", BuildVersion: "20271101000000", SourcePrefix: "aaaaaaaaaaaa"},
	} {
		if got, ok := ParseTag(tag); !ok || got != want {
			t.Errorf("%s: %+v %v", tag, got, ok)
		}
	}
	for _, tag := range []string{
		"fedora-41-os-20261101000000-aaaaaaaaaaaa", "ubuntu-2405-os-20261101000000-aaaaaaaaaaaa",
		"cachyos-server-os-20261101000000-aaaaaaaaaaaa", "cachyos-os-os-20261101000000-aaaaaaaaaaaa",
		"ubuntu-2404-desktop-k8s-1.35.10-20261101000000-aaaaaaaaaaaa", "debian-14-k8s-1.35.10-20261101000000-aaaaaaaaaaaa",
		"ubuntu-2404-k8s-os-20261101000000-aaaaaaaaaaaa", "ubuntu-2404-os-k8s-1.35.10-20261101000000-aaaaaaaaaaaa",
		"Ubuntu-2404-os-20261101000000-aaaaaaaaaaaa", "ubuntu-2404-os-20261301000000-aaaaaaaaaaaa", "latest", "",
	} {
		if info, ok := ParseTag(tag); ok {
			t.Errorf("%s accepted: %+v", tag, info)
		}
	}
}

// The artifact contract accepts any slug of a family, built in or not (catalog design 5): a new
// member of a known family is a catalog change only, and the approval gate at enqueue is the sole
// authority on whether it may be imported.
func TestContractAcceptsSlugsOfKnownFamilies(t *testing.T) {
	raw, _, _ := golden(t, "os")
	var q map[string]any
	if err := json.Unmarshal(raw, &q); err != nil {
		t.Fatal(err)
	}
	req := map[string]any{}
	for _, k := range []string{"kind", "arch", "variant", "source_commit", "upstream_checksum", "build_version"} {
		req[k] = q[k]
	}
	for os, want := range map[string]bool{"debian-13": true, "ubuntu-2404": true, "cachyos": true,
		"ubuntu-2404-desktop": true, "ubuntu-2604-desktop": true, "ubuntu-2804-desktop": true,
		"debian-14": true, "ubuntu-2804": true, "fedora-41": false} {
		req["os"] = os
		if got := requestValid(req) == nil; got != want {
			t.Errorf("%s: accepted %v, want %v", os, got, want)
		}
	}
}

func TestPortalVersionIsTheNextPatchWithDev(t *testing.T) {
	if !regexp.MustCompile(`^(?:0|[1-9][0-9]{0,3})\.(?:0|[1-9][0-9]{0,3})\.(?:0|[1-9][0-9]{0,3})-dev$`).MatchString(PortalVersion) {
		t.Fatalf("PortalVersion %q is not X.Y.Z-dev", PortalVersion)
	}
}
