package platformlife

import (
	"reflect"
	"strings"
	"testing"
)

func TestStoreClaimProfileDoesNotFailArgoAccessCheck(t *testing.T) {
	in := storeRunInstallation(t)
	in.Spec.Access.ArgoCD = testArgo
	in.Spec.ObjectStore.StorageProfile = "spec.access.argocd"

	if c, has := in.argoAccessCheck(nil, false); !has || c.Status != CheckOK {
		t.Fatalf("valid Argo access inherited the storage profile diagnostic: %+v", c)
	}
	if err := in.Validate(); err == nil || err.Error() != "spec.objectStore.storageProfile must be std" {
		t.Fatalf("expected only the storage profile diagnostic without its input value, got %v", err)
	}
}

func TestValidateStoreClaimSettings(t *testing.T) {
	for _, tc := range []struct {
		name             string
		tenant, internal int
		profile          string
		fields           []string
	}{
		{"minimum", 1, 1, "std", nil},
		{"maximum", 65536, 65536, "std", nil},
		{"missing tenant capacity", 0, 1, "std", []string{"tenantSizeGiB"}},
		{"missing internal capacity", 1, 0, "std", []string{"internalCapacityGiB"}},
		{"oversized tenant claim", 65537, 1, "std", []string{"tenantSizeGiB"}},
		{"oversized internal claim", 1, 65537, "std", []string{"internalCapacityGiB"}},
		{"wrong profile", 1, 1, "other", []string{"storageProfile"}},
		{"every claim field", 0, 65537, "", []string{"tenantSizeGiB", "internalCapacityGiB", "storageProfile"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := storeRunInstallation(t)
			s := in.Spec.ObjectStore
			s.TenantSizeGiB, s.InternalCapacityGiB, s.StorageProfile = tc.tenant, tc.internal, tc.profile
			err := in.Validate()
			if tc.fields == nil && err != nil {
				t.Fatalf("valid claim settings refused: %v", err)
			}
			if got := storeClaimFields(err); !reflect.DeepEqual(got, tc.fields) {
				t.Fatalf("installation validation named claim fields %q, want %q", got, tc.fields)
			}
		})
	}
}

// storeClaimFields lists the spec.objectStore fields that err names, in order.
func storeClaimFields(err error) []string {
	if err == nil {
		return nil
	}
	var fields []string
	for _, line := range strings.Split(err.Error(), "\n") {
		if rest, ok := strings.CutPrefix(line, "spec.objectStore."); ok {
			fields = append(fields, strings.Fields(rest)[0])
		}
	}
	return fields
}

func TestValidateForSaveKeepsOnlyUnchangedClaimSettings(t *testing.T) {
	legacy := func() *ObjectStoreSpec {
		s := storeRunInstallation(t).Spec.ObjectStore
		s.InternalCapacityGiB = 0
		return s
	}
	withTLS, resized := legacy(), legacy()
	withTLS.TLS = &StoreTLS{Mode: StoreTLSInternal}
	resized.TenantSizeGiB = 65537
	for _, tc := range []struct {
		name   string
		stored *Spec
		save   *ObjectStoreSpec
		fields []string
	}{
		{"new installation", nil, legacy(), []string{"internalCapacityGiB"}},
		{"previously absent", &Spec{}, legacy(), []string{"internalCapacityGiB"}},
		{"previously disabled", &Spec{ObjectStore: &ObjectStoreSpec{}}, legacy(), []string{"internalCapacityGiB"}},
		{"unchanged", &Spec{ObjectStore: legacy()}, legacy(), nil},
		{"TLS only", &Spec{ObjectStore: legacy()}, withTLS, nil},
		{"changed claim settings", &Spec{ObjectStore: legacy()}, resized, []string{"tenantSizeGiB", "internalCapacityGiB"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := storeRunInstallation(t)
			in.Spec.ObjectStore = tc.save
			if got := storeClaimFields(in.ValidateForSave(tc.stored)); !reflect.DeepEqual(got, tc.fields) {
				t.Fatalf("save validation named claim fields %q, want %q", got, tc.fields)
			}
			if storeClaimFields(in.Validate()) == nil {
				t.Fatal("strict validation accepted invalid claim settings")
			}
		})
	}
}
