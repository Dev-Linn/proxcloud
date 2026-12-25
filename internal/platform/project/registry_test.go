package project

import "testing"

// The port of HTTPS names the same registry whether it is written or not. Any other port is another registry.
func TestRegistryReference(t *testing.T) {
	const digest = "sha256:0000000000000000000000000000000000000000000000000000000000000000"
	for _, c := range []struct {
		host, image string
		want        registryNeed
		ok          bool
	}{
		{"registry.example.org", "registry.example.org/p/app:v1", registryNeed{repository: "p/app", tag: "v1"}, true},
		{"registry.example.org", "Registry.example.org:443/p/app", registryNeed{repository: "p/app", tag: "latest"}, true},
		{"registry.example.org:443", "registry.example.org/p/app:v1@" + digest, registryNeed{repository: "p/app", digest: digest}, true},
		{"registry.example.org:443", "registry.example.org:443/p/app@" + digest, registryNeed{repository: "p/app", digest: digest}, true},
		{"registry.example.org:8443", "registry.example.org:8443/p/app:v1", registryNeed{repository: "p/app", tag: "v1"}, true},
		{"registry.example.org", "registry.example.org:8443/p/app:v1", registryNeed{}, false},
		{"registry.example.org:8443", "registry.example.org/p/app:v1", registryNeed{}, false},
		{"registry.example.org:8443", "registry.example.org:443/p/app:v1", registryNeed{}, false},
		{"registry.example.org", "docker.io/p/app:v1", registryNeed{}, false},
	} {
		if got, ok := registryReference(c.host, c.image); ok != c.ok || ok && got != c.want {
			t.Errorf("%s in %s: %+v %v, want %+v %v", c.image, c.host, got, ok, c.want, c.ok)
		}
	}
}
