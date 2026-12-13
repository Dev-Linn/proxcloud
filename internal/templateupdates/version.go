package templateupdates

// PortalVersion is the version of this portal for a catalog entry's min_portal (only its X.Y.Z core counts). It is
// always the next patch of its branch with -dev: after a tag vX.Y.Z the pull request after the tag sets X.Y.(Z+1)-dev
// on the release branch, and main carries the next minor (X.(Y+1).0-dev). So a candidate and every build between tags
// carry the core of the release they become. `release_policy.py line` refuses a tag vX.Y.Z or vX.Y.Z-rc.N whose
// commit has another core here (docs/ci-release.md). No ldflags and no chart value set it.
const PortalVersion = "0.16.0-dev"
