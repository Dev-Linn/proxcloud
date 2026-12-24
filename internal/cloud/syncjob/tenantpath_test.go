package syncjob

import (
	"slices"
	"testing"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/cloud/kamaji"
	"github.com/mutex-solutions/proxcloud/internal/cloud/pve"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
)

// On which Proxmox nodes the path is called lost: servers a1 and a2 run on pve1, b1 on pve2, off is stopped on pve1.
func TestLostPaths(t *testing.T) {
	at := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	applied := externalservice.PVENetworkApplied{Since: at.Add(-5 * time.Minute), At: at}
	page := []pve.ClusterResource{{Name: "a1", Node: "pve1", Status: "running"}, {Name: "a2", Node: "pve1", Status: "running"},
		{Name: "b1", Node: "pve2", Status: "running"}, {Name: "off", Node: "pve1", Status: "stopped"}, {Name: "dark", Node: "pve3", Status: "running", NodeDown: true},
		{ID: "qemu/109", Node: "pve3", Status: "unknown", NodeDown: true}} // of a node that is down for long: no name either
	up := func(name string) kamaji.Worker { return kamaji.Worker{Name: name, Reports: true} }
	silent := func(name string, after time.Duration) kamaji.Worker {
		return kamaji.Worker{Name: name, Silent: true, Since: at.Add(after)}
	}
	for name, c := range map[string]struct {
		was     []string
		workers []kamaji.Worker
		unread  bool // a Kubernetes provider did not answer
		want    []string
	}{
		"all report":                                     {workers: []kamaji.Worker{up("a1"), up("a2"), up("b1")}},
		"all of a node stopped":                          {workers: []kamaji.Worker{silent("a1", time.Minute), silent("a2", time.Minute), up("b1")}, want: []string{"pve1"}},
		"of both nodes":                                  {workers: []kamaji.Worker{silent("a1", time.Minute), silent("b1", time.Minute)}, want: []string{"pve1", "pve2"}},
		"another worker of the node reports":             {workers: []kamaji.Worker{silent("a1", time.Minute), up("a2")}},
		"it was silent before the apply":                 {workers: []kamaji.Worker{silent("a1", -time.Hour)}},
		"silent since an apply shortly before":           {workers: []kamaji.Worker{silent("a1", -4*time.Minute)}, want: []string{"pve1"}},
		"it stopped long after the apply":                {workers: []kamaji.Worker{silent("a1", time.Hour)}},
		"its server is stopped, or its node is down":     {workers: []kamaji.Worker{silent("off", time.Minute), silent("dark", time.Minute)}},
		"a server of another site":                       {workers: []kamaji.Worker{silent("else", time.Minute)}},
		"lost and still silent, an hour later":           {was: []string{"pve1"}, workers: []kamaji.Worker{silent("a1", -time.Hour)}, want: []string{"pve1"}},
		"lost, and one reports again":                    {was: []string{"pve1"}, workers: []kamaji.Worker{silent("a1", time.Minute), up("a2")}},
		"lost, and its worker is replaced":               {was: []string{"pve1"}, workers: []kamaji.Worker{{Name: "a2"}}, want: []string{"pve1"}},
		"lost, and the replacement has no server yet":    {was: []string{"pve1"}, workers: []kamaji.Worker{{Name: "building"}}, want: []string{"pve1"}},
		"lost, and its worker's server is stopped":       {was: []string{"pve1"}, workers: []kamaji.Worker{silent("off", time.Minute)}, want: []string{"pve1"}},
		"lost, and its node is down":                     {was: []string{"pve3"}, workers: []kamaji.Worker{silent("dark", time.Minute)}, want: []string{"pve3"}},
		"lost, and its node is down for long":            {was: []string{"pve3"}, workers: []kamaji.Worker{silent("no-name", time.Minute)}, want: []string{"pve3"}},
		"lost, and the replacement is being cloned":      {was: []string{"pve1"}, workers: []kamaji.Worker{{Name: "off"}}, want: []string{"pve1"}},
		"lost, and only another node has a worker":       {was: []string{"pve1"}, workers: []kamaji.Worker{silent("b1", -time.Hour)}},
		"lost, and no worker is left":                    {was: []string{"pve1"}, workers: []kamaji.Worker{up("b1")}},
		"lost, and a Kubernetes provider did not answer": {was: []string{"pve1"}, unread: true, want: []string{"pve1"}},
	} {
		if got := lostPaths(applied, c.was, c.workers, page, !c.unread); !slices.Equal(got, c.want) {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
}
