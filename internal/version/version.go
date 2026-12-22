// Package version says which ProxCloud build is running.
package version

import (
	"strings"

	"github.com/mutex-solutions/proxcloud/internal/templateupdates"
)

// revision is what this binary was built from: the release tag (vX.Y.Z, vX.Y.Z-rc.N) or the commit. docker.yml, stage
// 35 of the installer and make image pass it to the image build (REVISION in deploy/Dockerfile; docker.yml checks the
// result, because the linker ignores a name it does not find). Empty in a build that passes none, like a plain go run.
var revision string

// String is the version people read: X.Y.Z or X.Y.Z-rc.N when the build named a release tag, X.Y.Z-dev+<short commit>
// when it named a commit, X.Y.Z-dev without a stamp.
func String() string { return of(revision) }

func of(revision string) string {
	switch {
	case revision == "":
		return templateupdates.PortalVersion
	case strings.HasPrefix(revision, "v"):
		return revision[1:]
	}
	return templateupdates.PortalVersion + "+" + revision[:min(7, len(revision))]
}
