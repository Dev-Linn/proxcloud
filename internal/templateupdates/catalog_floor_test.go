package templateupdates

import (
	"os"
	"testing"
)

// The release lead replaces catalogSerialFloor with the serial of the first
// published catalog (python3 images/vm_catalog.py floor) during release prep.
// The placeholder must not survive that step: it is above any real serial, so
// a release that kept it would refuse every catalog on every site. This is
// the release gate of the design's section 11 ("release floor"); the branch
// rule (not lower than the previous tag's floor) is the same edit, read off
// git tag by the release lead.
func TestCatalogSerialFloorPlaceholder(t *testing.T) {
	if catalogSerialFloor == catalogSerialFloorPlaceholder {
		if os.Getenv("RELEASE_PREP") != "" {
			t.Fatal("catalogSerialFloor is the release placeholder: set the serial of the current verified v1 catalog (python3 images/vm_catalog.py floor) before tagging")
		}
		t.Skip("release placeholder; the release-prep step replaces it and this test then refuses any other non-serial value")
	}
	if _, ok := catalogStamp(catalogSerialFloor); !ok {
		t.Fatalf("catalogSerialFloor %q is not a serial stamp", catalogSerialFloor)
	}
}
