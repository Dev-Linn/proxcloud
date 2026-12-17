package templateupdates

// catalogSerialFloorPlaceholder is the value of catalogSerialFloor until the
// release prep replaces it. A fetching mode (follow, pinned) built while it
// is set fetches nothing (NewCatalogReader polarizes the reader; the status
// reports refusal "catalog_floor_not_set") so the API still boots on any
// build of the branch, but the release gate (release_policy.py,
// TestCatalogSerialFloorPlaceholder) refuses a tag until it is gone. `off`
// mode reads no catalog at all and is unaffected.
const catalogSerialFloorPlaceholder = "99999999999999"

// The compiled serial floor (design 6.3): the serial of the current verified
// v1 catalog at the time this release is prepared. Every catalog with a
// serial below it is refused in every mode, including pinned and a fresh
// install, so a fresh or reset site cannot be fed a signed catalog older
// than its own release.
//
// Set during the release prep of v0.15.3-rc.1 to the serial of the current
// published, attestation-verified catalog v1, read with
//
//	python3 images/vm_catalog.py floor
//
// on main (the v0.15.2-rc.1 release prep set it to 20261215154507, the first
// catalog the `vm-catalog.yml` workflow published; a release branch's floor
// is never lowered below the floor of the previous tag on it).
//
// TestCatalogSerialFloorPlaceholder refuses a release until the placeholder
// is gone; the value must be a valid serial (a 20060102150405 stamp) and, on
// a release branch, must not be lower than the floor of the previous tag on
// that branch (the release lead reads it off git tag).
const catalogSerialFloor = "20261216020216"
