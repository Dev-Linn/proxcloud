package cloud

import (
	"reflect"
	"testing"
)

// A rollback takes the VM's protection tags back for a moment: the protection is up with another start or none. It runs on.
// One that has no sync yet is a new one, and so is the old one's end.
func TestMergeServerAddonsKeepsTheStartOfARunningProtection(t *testing.T) {
	row := func(pr map[string]any) map[string]any {
		return map[string]any{"server": map[string]any{"protection": pr}}
	}
	stored := map[string]any{"state": "active", "diskGb": 8, "since": "2026-11-07T01:00:00Z"}
	for name, tc := range map[string]struct{ read, want map[string]any }{
		"up, no start":           {map[string]any{"state": "degraded", "diskGb": 9}, map[string]any{"state": "degraded", "diskGb": 9, "since": "2026-11-07T01:00:00Z"}},
		"up, another start":      {map[string]any{"state": "active", "diskGb": 8, "since": "2026-11-05T01:00:00Z"}, stored},
		"syncing, no sync yet":   {map[string]any{"state": "syncing", "diskGb": 8, "lastSync": 0}, map[string]any{"state": "syncing", "diskGb": 8, "lastSync": 0}},
		"syncing, synced before": {map[string]any{"state": "syncing", "diskGb": 8, "lastSync": 9}, map[string]any{"state": "syncing", "diskGb": 8, "lastSync": 9, "since": "2026-11-07T01:00:00Z"}},
		"gone":                   {nil, nil},
		"on shared storage":      {map[string]any{"state": "active", "mode": "shared"}, map[string]any{"state": "active", "mode": "shared"}},
	} {
		fresh := row(tc.read)
		if tc.read == nil {
			delete(fresh["server"].(map[string]any), "protection")
		}
		MergeServerAddons(row(stored), row(stored), fresh)
		if got := fresh["server"].(map[string]any)["protection"]; tc.want == nil && got != nil || tc.want != nil && !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: protection %v, want %v", name, got, tc.want)
		}
	}
}
