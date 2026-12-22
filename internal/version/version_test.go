package version

import (
	"testing"

	"github.com/mutex-solutions/proxcloud/internal/templateupdates"
)

func TestOf(t *testing.T) {
	const dev = templateupdates.PortalVersion
	for revision, want := range map[string]string{
		"":            dev,
		"v0.17.0":     "0.17.0",
		"v1.2.3-rc.4": "1.2.3-rc.4",
		"60c989112f0e4b7a9d3c5e6f708192a3b4c5d6e7": dev + "+60c9891",
		"60c9891": dev + "+60c9891",
	} {
		if got := of(revision); got != want {
			t.Errorf("of(%q) = %q, want %q", revision, got, want)
		}
	}
	if String() != dev {
		t.Errorf("an unstamped build says %q, want %q", String(), dev)
	}
}
