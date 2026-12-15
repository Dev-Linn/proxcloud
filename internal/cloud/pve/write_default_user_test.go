package pve

import "testing"

// Set password targets this account: a slug that falls to "root" would change the wrong one.
func TestDefaultUserOfImageSlug(t *testing.T) {
	for slug, want := range map[string]string{
		"debian-13": "debian", "debian-13-desktop": "debian", "ubuntu-2604": "ubuntu", "ubuntu-2404-desktop": "ubuntu",
		"cachyos": "cachyos", "cachyos-desktop": "cachyos", "omarchy": "omarchy", "rhel-9": "cloud-user", "unknown-1": "root",
	} {
		if got := DefaultUserOf(slug); got != want {
			t.Errorf("DefaultUserOf(%q) = %q, want %q", slug, got, want)
		}
	}
}
