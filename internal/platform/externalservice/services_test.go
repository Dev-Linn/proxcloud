package externalservice

import "testing"

func TestProviderRegion(t *testing.T) {
	// A portal switch in east must not hide the region where sync runs.
	provider := func(kind, service string) map[string]any {
		return map[string]any{
			"provider": kind, "regions": map[string]any{"east": nil, "west": nil},
			"services": map[string]any{
				service:   map[string]any{"west": true},
				"network": map[string]any{"east": true, "west": true},
			},
		}
	}
	for _, tc := range []struct {
		name string
		cfg  map[string]any
		want string
	}{
		{"proxmox sync needs compute", provider("proxmox", "compute"), "west"},
		{"kamaji", provider("kamaji", "kubernetes"), "west"},
		{"dbaas", provider("dbaas", "database"), "west"},
		{"ceph-s3", provider("ceph-s3", "object-store"), "west"},
		{"rustfs", provider("rustfs", "object-store"), "west"},
		{"truenas", provider("truenas", "shares"), "west"},
		{"powerdns", provider("powerdns", "dns"), "west"},
		{"sandbox has no service gate", provider("sandbox", "sandbox"), "east"},
		{"none", nil, ""},
		{"one", map[string]any{"regions": map[string]any{"west": nil}}, "west"},
		{"blank with one region", map[string]any{"region": "  ", "regions": map[string]any{"west": nil}}, "west"},
		{"blank with several regions", map[string]any{
			"provider": "proxmox", "region": " \t ", "regions": map[string]any{"east": nil, "west": nil},
			"services": map[string]any{"compute": map[string]any{"west": true}},
		}, "west"},
		{"explicit", map[string]any{
			"region": "west", "regions": map[string]any{"east": nil, "west": nil},
			"services": map[string]any{"compute": map[string]any{"east": true}},
		}, "west"},
		{"first enabled by name", map[string]any{
			"provider": "sandbox",
			"regions":  map[string]any{"west": nil, "east": nil, "north": nil},
			"services": map[string]any{
				"compute":     map[string]any{"east": false, "west": true},
				"key-manager": map[string]any{"north": true},
			},
		}, "north"},
		{"no services on", map[string]any{
			"regions":  map[string]any{"west": nil, "east": nil},
			"services": map[string]any{"compute": map[string]any{"west": false, "east": false}},
		}, "east"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			es := &ExternalService{Config: tc.cfg}
			for name, read := range map[string]func() string{
				"Ceph": es.CephRegion, "PVE": es.PVERegion, "Kamaji": es.KamajiRegion,
				"Dbaas": es.DbaasRegion, "Sandbox": es.SandboxRegion,
			} {
				for i := range 100 {
					if got := read(); got != tc.want {
						t.Errorf("%s read %d: got %q, want %q", name, i, got, tc.want)
						break
					}
				}
			}
		})
	}
}

func TestServiceEnabledInRegion(t *testing.T) {
	svc := func(cfg map[string]any) *ExternalService { return &ExternalService{Config: cfg} }
	cases := []struct {
		name string
		es   *ExternalService
		slug string
		want bool
	}{
		{"no services map = everything on", svc(map[string]any{}), "key-manager", true},
		{"nil config = everything on", &ExternalService{}, "key-manager", true},
		{"enabled region", svc(map[string]any{"services": map[string]any{"key-manager": map[string]any{"RegionOne": true}}}), "key-manager", true},
		{"disabled region", svc(map[string]any{"services": map[string]any{"key-manager": map[string]any{"RegionOne": false}}}), "key-manager", false},
		{"slug absent from a non-empty map", svc(map[string]any{"services": map[string]any{"compute": map[string]any{"RegionOne": true}}}), "key-manager", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := c.es.ServiceEnabledInRegion(c.slug, "RegionOne"); got != c.want {
				t.Fatalf("got %v want %v", got, c.want)
			}
		})
	}
}

func TestObjectStoreEnabled(t *testing.T) {
	on := func(keys ...string) map[string]any {
		m := map[string]any{}
		for _, k := range keys {
			m[k] = true
		}
		return map[string]any{"object-store": m}
	}
	off := func(key string) map[string]any {
		return map[string]any{"object-store": map[string]any{key: false}}
	}
	sg1 := map[string]any{"sg1": map[string]any{}}
	for _, c := range []struct {
		name string
		cfg  map[string]any
		want bool
	}{
		{"managed store: signing region apart from the switch", map[string]any{"region": "us-east-1", "regions": sg1, "services": on("sg1")}, true},
		{"managed store switched off", map[string]any{"region": "us-east-1", "regions": sg1, "services": off("sg1")}, false},
		{"ceph row on", map[string]any{"region": "zg", "services": on("zg")}, true},
		{"ceph row off", map[string]any{"region": "zg", "services": off("zg")}, false},
		{"a switch of a region the row does not have", map[string]any{"region": "zg", "regions": map[string]any{"zg": map[string]any{}}, "services": on("old")}, false},
		{"no services map = on", map[string]any{"region": "zg"}, true},
		{"nothing for object-store", map[string]any{"region": "zg", "services": map[string]any{"compute": map[string]any{"zg": true}}}, false},
	} {
		if got := (&ExternalService{Config: c.cfg}).ObjectStoreEnabled(); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
		// A DISABLED provider: the store with its switch apart is not read, one with a single key as before.
		regions, _ := c.cfg["regions"].(map[string]any)
		_, apart := regions["sg1"]
		if got := (&ExternalService{Status: StatusDisabled, Config: c.cfg}).ObjectStoreEnabled(); got != (c.want && !apart) {
			t.Errorf("%s, DISABLED: got %v, want %v", c.name, got, c.want && !apart)
		}
	}
}
