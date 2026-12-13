package project

import (
	"testing"

	"github.com/mutex-solutions/proxcloud/internal/cloud"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
)

func TestS3LocationEndpoint(t *testing.T) {
	const url = "https://s3.example.test:9443"
	for _, tc := range []struct {
		name, provider, endpoint, region, defaultRegion string
		want                                            string
	}{
		{"RustFS", "rustfs", url + "/", "eu", "other", url},
		{"Ceph RGW", "ceph-s3", url, "eu", "", url},
		{"fallback location", "rustfs", url, "", "eu", url},
		{"provider region", "rustfs", url, "", "", url},
		{"other region", "rustfs", url, "west", "eu", ""},
		{"not S3", "truenas", url, "eu", "", ""},
		{"compute", "proxmox", url, "eu", "", ""},
		{"no data endpoint", "rustfs", "", "eu", "", ""},
		{"not absolute", "rustfs", "s3.example.test", "eu", "", ""},
		{"userinfo", "ceph-s3", "https://demo@s3.example.test", "eu", "", ""},
		{"query", "rustfs", url + "?param=test", "eu", "", ""},
		{"fragment", "rustfs", url + "#test", "eu", "", ""},
		{"non HTTP", "rustfs", "file:///sample", "eu", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			es := &externalservice.ExternalService{ID: "s3", Config: map[string]any{"provider": tc.provider, "region": "eu", "s3Endpoint": tc.endpoint, "adminApiUrl": "https://admin.example.test"}}
			project := &Project{Services: []any{map[string]any{"serviceId": es.ID, "region": tc.region}}}
			if got := s3LocationEndpoint(es, project, tc.defaultRegion, "eu", []string{cloud.TypeBucket}, func() bool { return true }); got != tc.want {
				t.Fatalf("got %q want %q", got, tc.want)
			}
			if got := s3LocationEndpoint(es, project, tc.defaultRegion, "eu", []string{cloud.TypeBucket}, func() bool { return false }); got != "" {
				t.Fatal("endpoint returned without API access")
			}
			if got := s3LocationEndpoint(es, project, tc.defaultRegion, "eu", []string{cloud.TypeServer}, func() bool { return true }); got != "" {
				t.Fatal("non-bucket location received endpoint")
			}
		})
	}
}
