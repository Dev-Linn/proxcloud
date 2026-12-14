package project

import (
	"testing"

	"github.com/mutex-solutions/proxcloud/internal/cloud/dbaas"
)

// Only the subsequent source lookup can establish whether binlogs are available.
// Neither the requested target size nor a client-supplied flag can opt into PITR.
func TestMariaDBRestoreIgnoresClientPITR(t *testing.T) {
	const source = "pc-d-0abc1234"
	const instant = "2026-11-01T09:30:00Z"
	for _, replicas := range []float64{1, 3} {
		spec, err := dbaasSpecFromData("p1", map[string]any{
			"name": "recovered", "engine": dbaas.EngineMariaDB, "version": "11.8",
			"replicas": replicas, "cpu": float64(2), "memoryGiB": float64(4), "storageGiB": float64(20),
			"restoreFrom": map[string]any{"sourceDatabaseId": source, "targetTime": instant, "pitr": true},
		})
		if err != nil {
			t.Fatal(err)
		}
		want := dbaas.RestoreSource{SourceID: source, TargetTime: instant}
		if spec.RestoreFrom == nil || *spec.RestoreFrom != want {
			t.Errorf("%v target replicas: parsed restore = %+v, want %+v", replicas, spec.RestoreFrom, want)
		}
	}
}
