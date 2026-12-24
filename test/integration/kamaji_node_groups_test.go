//go:build integration

package integration

import (
	"cmp"
	"context"
	"crypto/md5"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/mutex-solutions/proxcloud/internal/cloud"
	"github.com/mutex-solutions/proxcloud/internal/cloud/kamaji"
	"github.com/mutex-solutions/proxcloud/internal/cloud/kamajik8s"
	"github.com/mutex-solutions/proxcloud/internal/cloud/syncjob"
	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/audit"
	"github.com/mutex-solutions/proxcloud/internal/platform/billing"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
	"github.com/mutex-solutions/proxcloud/internal/platform/org"
	"github.com/mutex-solutions/proxcloud/internal/platform/project"
	"github.com/mutex-solutions/proxcloud/internal/platform/pveflavor"
	"github.com/mutex-solutions/proxcloud/internal/platform/user"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
	"github.com/mutex-solutions/proxcloud/pkg/textcrypt"
)

// A node group edit on the real flavor catalog, whose Get returns a retired row and nil for a deleted one, and whose
// pveFlavorOf answers a 400 for both. A fake that returned nil for "retired" is how this broke while tested.
func TestNodeGroupEditWithARetiredFlavor(t *testing.T) {
	ctx := context.Background()
	db := freshPG(t)
	flavors := pveflavor.New(db)
	for _, f := range []*pveflavor.Flavor{
		{Slug: "old", VCPUs: 2, RAMMb: 2048, DiskGb: 20, Active: false},
		{Slug: "new", VCPUs: 2, RAMMb: 2048, DiskGb: 20, Active: true},
	} {
		if err := flavors.Save(ctx, f); err != nil {
			t.Fatal(err)
		}
	}
	rows := cloud.NewRepo(db)
	h := project.NewHandler(project.NewService(project.NewRepo(db), nil, nil, nil, nil), nil, nil, nil, nil, nil, rows, externalservice.NewService(externalservice.NewRepo(db), nil), nil, nil, "")
	h.SetPVEFlavors(flavors)
	compute := &externalservice.ExternalService{ID: "svc", Config: map[string]any{"provider": "proxmox"}}
	d := kamaji.ClusterDefaults{RootVolumeGiB: 30}
	// The quota counts an edit from the cluster's worker rows: p1 runs two workers, p2 the three of the last case.
	pid := "p1"
	seedWorkers(t, rows, "p1", "pc-c-1-w", 100, 2, 30)
	seedWorkers(t, rows, "p2", "pc-c-1-w", 200, 3, 100)

	row := func(groups ...map[string]any) *cloud.CloudResource {
		raw := make([]any, len(groups))
		for i, g := range groups {
			raw[i] = g
		}
		return &cloud.CloudResource{ExternalID: "pc-c-1", Data: map[string]any{"cluster": map[string]any{"node_groups": raw}}}
	}
	running := func(name, flavor string, count float64) map[string]any {
		return map[string]any{"name": name, "flavor_id": flavor, "count": count, "root_volume_gib": float64(30)}
	}
	edit := func(quota map[string]any, cr *cloud.CloudResource, groups ...kamaji.NodeGroup) error {
		_, err := h.KamajiCheckNodeGroups(ctx, &project.Project{ID: pid, Quota: quota}, compute, d, mgmt(), cr, groups)
		return err
	}
	want4xx := func(what string, err error, status int) {
		t.Helper()
		var he *httpx.HTTPError
		if !errors.As(err, &he) || he.Status != status {
			t.Errorf("%s: %v, want %d", what, err, status)
		}
	}
	noRoom := map[string]any{"servers": 0}

	if err := edit(nil, row(running("w", "old", 2)), kamaji.NodeGroup{Name: "w", FlavorID: "new", Count: 2}); err != nil {
		t.Errorf("move off a retired flavor: %v", err)
	}
	if err := edit(noRoom, row(running("w", "old", 2)), kamaji.NodeGroup{Name: "w", FlavorID: "new", Count: 2}); err != nil {
		t.Errorf("a move at the limit asks for nothing, the retired flavor still has its size: %v", err)
	}
	if err := edit(nil, row(running("a", "old", 1), running("b", "old", 1)),
		kamaji.NodeGroup{Name: "a", FlavorID: "new", Count: 1}, kamaji.NodeGroup{Name: "b", FlavorID: "old", Count: 3}); err != nil {
		t.Errorf("one group moves, another stays on the retired flavor and scales: %v", err)
	}
	want4xx("a new group on a retired flavor", edit(nil, row(running("w", "old", 1)),
		kamaji.NodeGroup{Name: "w", FlavorID: "old", Count: 1}, kamaji.NodeGroup{Name: "other", FlavorID: "old", Count: 1}), http.StatusBadRequest)
	want4xx("a group moving onto a retired flavor", edit(nil, row(running("w", "new", 1)), kamaji.NodeGroup{Name: "w", FlavorID: "old", Count: 1}), http.StatusBadRequest)
	want4xx("over the quota", edit(noRoom, row(running("w", "new", 1)), kamaji.NodeGroup{Name: "w", FlavorID: "new", Count: 2}), http.StatusConflict)

	// Deleted, not retired: the move still works, and counts the old workers as nothing.
	if err := flavors.Delete(ctx, "old"); err != nil {
		t.Fatal(err)
	}
	if err := edit(nil, row(running("w", "old", 2)), kamaji.NodeGroup{Name: "w", FlavorID: "new", Count: 2}); err != nil {
		t.Errorf("move off a deleted flavor: %v", err)
	}
	want4xx("a move off a deleted flavor needs room", edit(noRoom, row(running("w", "old", 2)), kamaji.NodeGroup{Name: "w", FlavorID: "new", Count: 2}), http.StatusConflict)
	err := edit(nil, row(running("w", "old", 2)), kamaji.NodeGroup{Name: "w", FlavorID: "old", Count: 3})
	want4xx("staying on a deleted flavor", err, http.StatusBadRequest)
	if err != nil && !strings.Contains(err.Error(), "flavor") {
		t.Errorf("the refusal should name the flavor: %v", err)
	}

	// The reported 409: 3 x 100 GiB down to 2 x 100, with no disk left.
	pid = "p2"
	big := map[string]any{"name": "w", "flavor_id": "new", "count": float64(3), "root_volume_gib": float64(100)}
	if err := edit(map[string]any{"diskGb": 0}, row(big), kamaji.NodeGroup{Name: "w", FlavorID: "new", Count: 2, RootVolumeGiB: 100}); err != nil {
		t.Errorf("scale down a 100 GiB group: %v", err)
	}
}

// mdKube is a management cluster that answers the list of MachineDeployments with mds, or with err, and the list
// of Applications with apps (the sibling clusters' live values).
type mdKube struct {
	kamaji.K8sAPI
	mds  []map[string]any
	apps []map[string]any
	err  error
}

func (k *mdKube) ListMachineDeployments(context.Context, string, string) ([]map[string]any, error) {
	return k.mds, k.err
}

func (k *mdKube) ListApplications(context.Context, string, string) ([]map[string]any, error) {
	return k.apps, nil
}

// mgmt is the Kubernetes provider of a management cluster that holds the MachineDeployments mds.
func mgmt(mds ...map[string]any) *kamaji.Service {
	return mgmtApps(nil, mds...)
}

// mgmtApps is mgmt with the Applications apps on the management cluster too.
func mgmtApps(apps []map[string]any, mds ...map[string]any) *kamaji.Service {
	return kamaji.NewWithAPI(&mdKube{mds: mds, apps: apps}, kamaji.Config{}, "k8s")
}

// object is a MachineDeployment of cluster pc-c-1 as the API server answers it: node group group on node n1, named
// pc-c-1-<group>-n1 like the workers seedWorkers stores for the prefix pc-c-1-<group>.
func object(group string, deleting bool) map[string]any {
	meta := map[string]any{"name": "pc-c-1-" + group + "-n1", "namespace": "pc-p",
		"labels": map[string]any{"cluster.x-k8s.io/cluster-name": "pc-c-1", "proxcloud.io/node-group": group}}
	if deleting {
		meta["deletionTimestamp"] = "2026-12-07T00:00:00Z"
	}
	return map[string]any{"metadata": meta}
}

// seedWorkers stores n workers of a cluster as the provider sync does: a SERVER row named after the cluster's id, and
// its root disk as a VOLUME row of its own, tied to the server by vmid. The quota's usage reads these rows. A worker is
// a clone Cluster API made: its identity is the creation time it shares with its node template, not a stamp.
func seedWorkers(t *testing.T, rows *cloud.Repo, projectID, namePrefix string, firstVMID, n, rootGiB int) {
	t.Helper()
	seedServers(t, rows, projectID, namePrefix, "m-1793988485", firstVMID, n, rootGiB)
}

// seedServers is seedWorkers for any server: identity is "c-<unix>" on one the portal created.
func seedServers(t *testing.T, rows *cloud.Repo, projectID, namePrefix, identity string, firstVMID, n, rootGiB int) {
	t.Helper()
	for i := range n {
		vmid := firstVMID + i
		name := fmt.Sprintf("%s-n1-%d", namePrefix, i)
		for _, cr := range []*cloud.CloudResource{
			{Type: cloud.TypeServer, ExternalID: strconv.Itoa(vmid), Data: map[string]any{"identity": identity, "server": map[string]any{
				"name": name, "status": "ACTIVE", "flavor": map[string]any{"vcpus": 2, "ram": 2048}}}},
			{Type: cloud.TypeVolume, ExternalID: fmt.Sprintf("local:vm-%d-disk-0", vmid), Data: map[string]any{"volume": map[string]any{
				"name": name + "-scsi0", "size": rootGiB, "bootable": true, "vmid": vmid, "identity": identity}}},
		} {
			cr.ProjectID, cr.ServiceID = projectID, "svc"
			if _, err := rows.Insert(context.Background(), cr); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// A node group edit asks for the new groups less the workers the cluster holds, and that must be the workers the usage
// counts: its SERVER rows and their root disks. The row's `replicas` is the Machines that exist, which is more than
// the rows right after a scale-down (the row is up to 15 minutes old) and right after a scale-up (the Machines exist,
// their VMs not yet): subtracting it let the next edit pass the project's quota (#667).
func TestNodeGroupEditQuotaCountsFromTheWorkerRows(t *testing.T) {
	ctx := context.Background()
	db := freshPG(t)
	flavors := pveflavor.New(db)
	for _, f := range []*pveflavor.Flavor{{Slug: "f", VCPUs: 2, RAMMb: 2048, DiskGb: 20, Active: true}, {Slug: "g", VCPUs: 4, RAMMb: 4096, DiskGb: 20, Active: true}} {
		if err := flavors.Save(ctx, f); err != nil {
			t.Fatal(err)
		}
	}
	rows := cloud.NewRepo(db)
	h := project.NewHandler(project.NewService(project.NewRepo(db), nil, nil, nil, nil), nil, nil, nil, nil, nil, rows, externalservice.NewService(externalservice.NewRepo(db), nil), nil, nil, "")
	h.SetPVEFlavors(flavors)
	compute := &externalservice.ExternalService{ID: "svc", Config: map[string]any{"provider": "proxmox"}}
	d := kamaji.ClusterDefaults{RootVolumeGiB: 30}

	// The cluster's row: one group "w" on flavor f with 30 GiB roots, as the sync last saw it.
	cluster := func(count, replicas int) *cloud.CloudResource {
		return &cloud.CloudResource{ExternalID: "pc-c-1", Data: map[string]any{"cluster": map[string]any{"node_groups": []any{map[string]any{
			"name": "w", "flavor_id": "f", "count": float64(count), "replicas": float64(replicas), "root_volume_gib": float64(30)}}}}}
	}
	// One worker, and four servers named like workers whose rows have no stamp.
	namedAlike := func(p string) {
		seedWorkers(t, rows, p, "pc-c-1-w", 100, 1, 30)
		seedWorkers(t, rows, p, "pc-c-1-mine", 300, 4, 30)
	}
	workers := func(n int) func(string) {
		return func(p string) { seedWorkers(t, rows, p, "pc-c-1-w", 100, n, 30) }
	}
	// One worker of w, and four of a node group "gone" that the row does not hold.
	leftovers := func(p string) {
		seedWorkers(t, rows, p, "pc-c-1-w", 100, 1, 30)
		seedWorkers(t, rows, p, "pc-c-1-gone", 300, 4, 30)
	}
	standing := []map[string]any{object("w", false), object("gone", false)}
	relabel := func(md map[string]any, key, value string) map[string]any {
		labels := md["metadata"].(map[string]any)["labels"].(map[string]any)
		if value == "" {
			delete(labels, key)
		} else {
			labels[key] = value
		}
		return md
	}
	// appGroup and siblingApp are a sibling cluster's live Application values: what it asks Proxmox for.
	appGroup := func(count, cores, memMiB, rootGiB int) map[string]any {
		return map[string]any{"name": "w", "machineFlavor": "f", "machineCount": float64(count), "machineCores": float64(cores),
			"machineMemoryMiB": float64(memMiB), "machineRootVolume": map[string]any{"diskSize": float64(rootGiB)}}
	}
	siblingApp := func(p, id string, groups ...map[string]any) map[string]any {
		g := make([]any, len(groups))
		for i := range groups {
			g[i] = groups[i]
		}
		values := map[string]any{"proxmox": map[string]any{"pool": "pc-" + p}, "nodeGroups": g}
		return map[string]any{
			"metadata": map[string]any{"name": id, "labels": map[string]any{
				kamaji.LabelManagedBy: kamaji.ManagedByValue, kamaji.LabelService: "k8s", kamaji.LabelProject: p}},
			"spec": map[string]any{"source": map[string]any{"helm": map[string]any{"valuesObject": values}}},
		}
	}
	for _, c := range []struct {
		name      string
		seed      func(projectID string)
		row       *cloud.CloudResource
		quota     map[string]any
		to        int
		flavor    string                          // the flavor the edit puts w on; "" = f, the one it is on
		wantLimit string                          // the key the refusal names; "" = the edit passes
		mds       []map[string]any                // the cluster's MachineDeployments on the management cluster
		apps      func(p string) []map[string]any // the Applications on the management cluster (this cluster and its siblings)
		wantText  string                          // what the refusal must also say; "" = not checked
	}{
		{name: "the row still says 5 after a scale-down to 1 (5 Machines seen, 1 worker row): 1 + 8 more is over 5 servers",
			seed: func(p string) { seedWorkers(t, rows, p, "pc-c-1-w", 100, 1, 30) },
			row:  cluster(5, 5), quota: map[string]any{"servers": 5}, to: 9, wantLimit: "servers"},
		{name: "a fresh row after a scale-up to 5 (5 Machines exist, 1 VM has its row): the same, no refresh can hide it",
			seed: func(p string) { seedWorkers(t, rows, p, "pc-c-1-w", 100, 1, 30) },
			row:  cluster(5, 5), quota: map[string]any{"vcpus": 10}, to: 9, wantLimit: "vcpus"},
		{name: "the root disks count from their VOLUME rows: 30 GiB in use, 9 x 30 asked, limit 150",
			seed: func(p string) { seedWorkers(t, rows, p, "pc-c-1-w", 100, 1, 30) },
			row:  cluster(5, 5), quota: map[string]any{"diskGb": 150}, to: 9, wantLimit: "diskGb"},
		{name: "an edit that changes nothing passes at the limit",
			seed: func(p string) { seedWorkers(t, rows, p, "pc-c-1-w", 100, 5, 30) },
			row:  cluster(5, 5), quota: map[string]any{"servers": 5, "vcpus": 10, "ramMb": 10240, "diskGb": 150}, to: 5},
		{name: "a scale-down passes over the limit",
			seed: func(p string) { seedWorkers(t, rows, p, "pc-c-1-w", 100, 5, 30) },
			row:  cluster(5, 5), quota: map[string]any{"servers": 2, "diskGb": 10}, to: 3},
		{name: "one more than the limit is refused",
			seed: func(p string) { seedWorkers(t, rows, p, "pc-c-1-w", 100, 5, 30) },
			row:  cluster(5, 5), quota: map[string]any{"servers": 5}, to: 6, wantLimit: "servers"},
		{name: "another cluster's workers are not this cluster's: 1 + 3 in use, 1 more fits in 5",
			seed: func(p string) {
				seedWorkers(t, rows, p, "pc-c-1-w", 100, 1, 30)
				seedWorkers(t, rows, p, "pc-c-2-w", 200, 3, 30)
			},
			row: cluster(1, 1), quota: map[string]any{"servers": 5}, to: 2},
		{name: "and 2 more do not",
			seed: func(p string) {
				seedWorkers(t, rows, p, "pc-c-1-w", 100, 1, 30)
				seedWorkers(t, rows, p, "pc-c-2-w", 200, 3, 30)
			},
			row: cluster(1, 1), quota: map[string]any{"servers": 5}, to: 3, wantLimit: "servers"},
		// A tenant may name a server after a cluster's id. One the portal created carries its creation stamp and is no
		// worker: with the row still at 5 after a scale-down to 1, four of them must not stand in for the four workers
		// that are gone (9 servers at a limit of 5).
		{name: "a tenant's servers named like workers are no workers: stale row of 5, 1 worker + 4 such servers, 4 more workers asked",
			seed: func(p string) {
				seedWorkers(t, rows, p, "pc-c-1-w", 100, 1, 30)
				seedServers(t, rows, p, "pc-c-1-mine", "c-1793990000", 300, 4, 30)
			},
			row: cluster(5, 5), quota: map[string]any{"servers": 5}, to: 5, wantLimit: "servers"},
		{name: "and their root disks are not the cluster's: 5 x 30 GiB in use, 4 x 30 more asked, limit 150",
			seed: func(p string) {
				seedWorkers(t, rows, p, "pc-c-1-w", 100, 1, 30)
				seedServers(t, rows, p, "pc-c-1-mine", "c-1793990000", 300, 4, 30)
			},
			row: cluster(5, 5), quota: map[string]any{"diskGb": 150}, to: 5, wantLimit: "diskGb"},
		{name: "with such servers an edit that changes nothing still passes at the limit",
			seed: func(p string) {
				seedWorkers(t, rows, p, "pc-c-1-w", 100, 3, 30)
				seedServers(t, rows, p, "pc-c-1-mine", "c-1793990000", 300, 2, 30)
			},
			row: cluster(3, 3), quota: map[string]any{"servers": 5, "vcpus": 10, "ramMb": 10240, "diskGb": 150}, to: 3},
		// A server with no stamp on its row cannot be told from a worker. The difference from the row's replicas stays
		// the least an edit asks for, so with a fresh row it makes no room.
		{name: "servers with no stamp named like workers make no room while the row is fresh: 1 worker + 4 servers, 4 more workers asked",
			seed: func(p string) {
				seedWorkers(t, rows, p, "pc-c-1-w", 100, 1, 30)
				seedWorkers(t, rows, p, "pc-c-1-mine", 300, 4, 30)
			},
			row: cluster(1, 1), quota: map[string]any{"servers": 5}, to: 5, wantLimit: "servers"},
		// While a scale-up is cloning, the workers with no row yet are asked for again: a scale-down to more workers than
		// have a row is counted as its final total, and is refused when that is over the limit.
		{name: "a scale-down while a scale-up is cloning counts its final total: 1 worker row + 2 other servers, 5 to 4 is 7",
			seed: func(p string) {
				seedWorkers(t, rows, p, "pc-c-1-w", 100, 1, 30)
				seedServers(t, rows, p, "web", "c-1793990000", 300, 2, 30)
			},
			row: cluster(5, 5), quota: map[string]any{"servers": 5}, to: 4, wantLimit: "servers"},
		{name: "and 5 to 3 fits: 3 in use, 2 more",
			seed: func(p string) {
				seedWorkers(t, rows, p, "pc-c-1-w", 100, 1, 30)
				seedServers(t, rows, p, "web", "c-1793990000", 300, 2, 30)
			},
			row: cluster(5, 5), quota: map[string]any{"servers": 5}, to: 3},
		// Each row below holds one part of the check that the rows above pass without.
		{name: "memory counts from the worker rows too: stale row of 5, 1 worker row, 2048 MiB in use, 8 x 2048 more asked, limit 10240",
			seed: func(p string) { seedWorkers(t, rows, p, "pc-c-1-w", 100, 1, 30) },
			row:  cluster(5, 5), quota: map[string]any{"ramMb": 10240}, to: 9, wantLimit: "ramMb"},
		{name: "the row's replicas stay the least an edit asks for in vcpus: fresh row of 1, 1 worker + 4 servers with no stamp, 4 more workers asked",
			seed: namedAlike,
			row:  cluster(1, 1), quota: map[string]any{"vcpus": 10}, to: 5, wantLimit: "vcpus"},
		{name: "and in memory",
			seed: namedAlike,
			row:  cluster(1, 1), quota: map[string]any{"ramMb": 10240}, to: 5, wantLimit: "ramMb"},
		{name: "and in disk",
			seed: namedAlike,
			row:  cluster(1, 1), quota: map[string]any{"diskGb": 150}, to: 5, wantLimit: "diskGb"},
		{name: "only a worker's root disk is the cluster's: stale row of 5, 1 worker with a 30 and a 120 GiB disk, 4 x 30 more asked, limit 150",
			seed: func(p string) {
				seedWorkers(t, rows, p, "pc-c-1-w", 100, 1, 30)
				if _, err := rows.Insert(ctx, &cloud.CloudResource{ProjectID: p, ServiceID: "svc", Type: cloud.TypeVolume, ExternalID: "local:vm-100-disk-1",
					Data: map[string]any{"volume": map[string]any{"name": "data", "size": 120, "bootable": false, "vmid": 100}}}); err != nil {
					t.Fatal(err)
				}
			},
			row: cluster(5, 5), quota: map[string]any{"diskGb": 150}, to: 5, wantLimit: "diskGb"},
		{name: "a cluster whose id starts alike is another cluster: stale row of 4, 1 worker + 3 of pc-c-10, 3 more workers asked, limit 5",
			seed: func(p string) {
				seedWorkers(t, rows, p, "pc-c-1-w", 100, 1, 30)
				seedWorkers(t, rows, p, "pc-c-10-w", 200, 3, 30)
			},
			row: cluster(4, 4), quota: map[string]any{"servers": 5}, to: 4, wantLimit: "servers"},
		// A group holds more workers than its count for a time: one more while it replaces its workers one by one, the
		// old ones next to the new ones while it moves to another Proxmox node, those of a scale-down that are not gone
		// yet. The cluster's row has them in `replicas`, and they have rows. They leave, so they make no room: an edit to
		// more than the group's count is counted as what the project holds once it has settled, each worker once.
		{name: "the one more worker of a rolling replacement makes no room: count 3, 4 Machines, 4 worker rows, an edit to 4 settles at 4 servers, limit 3",
			seed: workers(4), row: cluster(3, 4), quota: map[string]any{"servers": 3}, to: 4, wantLimit: "servers"},
		{name: "and none in vcpus: 4 x 2 at a limit of 6",
			seed: workers(4), row: cluster(3, 4), quota: map[string]any{"vcpus": 6}, to: 4, wantLimit: "vcpus"},
		{name: "and none in memory: 4 x 2048 at a limit of 6144",
			seed: workers(4), row: cluster(3, 4), quota: map[string]any{"ramMb": 6144}, to: 4, wantLimit: "ramMb"},
		{name: "and none in disk: 4 x 30 at a limit of 90",
			seed: workers(4), row: cluster(3, 4), quota: map[string]any{"diskGb": 90}, to: 4, wantLimit: "diskGb"},
		{name: "the worker that leaves is not counted next to the one asked for: the same edit fits limits of 4 workers",
			seed: workers(4), row: cluster(3, 4), quota: map[string]any{"servers": 4, "vcpus": 8, "ramMb": 8192, "diskGb": 120}, to: 4},
		{name: "an edit that changes nothing during a rolling replacement passes at the limit, with 4 servers in use",
			seed: workers(4), row: cluster(3, 4), quota: map[string]any{"servers": 3, "vcpus": 6, "ramMb": 6144, "diskGb": 90}, to: 3},
		{name: "old and new workers of a group that moves to another node: count 3, 6 Machines, 6 worker rows, an edit that changes nothing passes at 3",
			seed: workers(6), row: cluster(3, 6), quota: map[string]any{"servers": 3, "diskGb": 90}, to: 3},
		{name: "and an edit to 4 is one more, not four: it fits a limit of 4",
			seed: workers(6), row: cluster(3, 6), quota: map[string]any{"servers": 4, "vcpus": 8, "ramMb": 8192, "diskGb": 120}, to: 4},
		{name: "and not a limit of 3",
			seed: workers(6), row: cluster(3, 6), quota: map[string]any{"servers": 3}, to: 4, wantLimit: "servers"},
		{name: "with one new worker not a server yet (5 worker rows of 6 Machines) the edit to 4 still fits 4",
			seed: workers(5), row: cluster(3, 6), quota: map[string]any{"servers": 4, "diskGb": 120}, to: 4},
		{name: "and still not 3",
			seed: workers(5), row: cluster(3, 6), quota: map[string]any{"diskGb": 90}, to: 4, wantLimit: "diskGb"},
		{name: "a scale-down from 5 to 1 whose workers are not gone yet (count 1, 5 Machines, 5 worker rows): back to 4 fits a limit of 5",
			seed: workers(5), row: cluster(1, 5), quota: map[string]any{"servers": 5}, to: 4},
		{name: "and not a limit of 3, which the scale-down itself passed",
			seed: workers(5), row: cluster(1, 5), quota: map[string]any{"servers": 3}, to: 4, wantLimit: "servers"},
		{name: "what leaves is counted from the worker rows, not from the Machines: count 3, 4 Machines, 5 worker rows, an edit to 4 settles at 4 and fits 4",
			seed: workers(5), row: cluster(3, 4), quota: map[string]any{"servers": 4, "diskGb": 120}, to: 4},
		{name: "and not 3",
			seed: workers(5), row: cluster(3, 4), quota: map[string]any{"servers": 3}, to: 4, wantLimit: "servers"},
		// The count is read from the cluster's row. A row read during a replacement and older than a scale-up to 4 takes
		// the same edit to 4, which changes nothing by then, for one that adds a worker: it is refused when the project
		// would end over a limit, here by a server created while the fourth worker was no server yet. The two rows above
		// are that row after a scale-up to 5: the edit down to 4 fits 4 with 5 servers in use, and not 3. With a fresh
		// row of 5 it passes ("a scale-down passes over the limit").
		{name: "a count older than a scale-up: count 3, 4 Machines, 4 worker rows and 1 other server, the edit to 4 is refused at a limit of 4",
			seed: func(p string) {
				seedWorkers(t, rows, p, "pc-c-1-w", 100, 4, 30)
				seedServers(t, rows, p, "web", "c-1793990000", 300, 1, 30)
			},
			row: cluster(3, 4), quota: map[string]any{"servers": 4}, to: 4, wantLimit: "servers"},
		// No more than the count is not enough to ask for nothing: the workers that are no servers yet are asked for.
		{name: "an edit to the count while a scale-up is cloning is counted as its total: count 5, 5 Machines, 3 worker rows, limit 4",
			seed: workers(3), row: cluster(5, 5), quota: map[string]any{"servers": 4}, to: 5, wantLimit: "servers"},
		// The check by the worker rows and the replicas runs first: an edit it refuses keeps its answer where the new
		// rule would refuse it for an earlier key (4 servers at a limit of 3 here).
		{name: "an edit refused for vcpus before is still refused for vcpus: 4 workers on a 4-vCPU flavor, 8 in use and 8 more, limit 10",
			seed: workers(4), row: cluster(3, 4), quota: map[string]any{"servers": 3, "vcpus": 10}, to: 4, flavor: "g", wantLimit: "vcpus"},
		{name: "and one refused for memory, for memory: 8192 in use and 8192 more, limit 9000",
			seed: workers(4), row: cluster(3, 4), quota: map[string]any{"servers": 3, "ramMb": 9000}, to: 4, flavor: "g", wantLimit: "ramMb"},
		// Only this cluster's workers leave the usage. The one more worker another cluster of the project is replacing
		// stays in it, as for any create: the edit is refused while that worker exists, though the project ends at 7.
		{name: "another cluster's replacement stays in the usage: both clusters 3 + 1 replacing, the edit of the first to 4 is refused at a limit of 7",
			seed: func(p string) {
				seedWorkers(t, rows, p, "pc-c-1-w", 100, 4, 30)
				seedWorkers(t, rows, p, "pc-c-2-w", 200, 4, 30)
			},
			row: cluster(3, 4), quota: map[string]any{"servers": 7}, to: 4, wantLimit: "servers"},
		{name: "and passes once the other cluster has its 3 workers again",
			seed: func(p string) {
				seedWorkers(t, rows, p, "pc-c-1-w", 100, 4, 30)
				seedWorkers(t, rows, p, "pc-c-2-w", 200, 3, 30)
			},
			row: cluster(3, 4), quota: map[string]any{"servers": 7}, to: 4},
		// The workers of a node group that neither the row nor the edit names are told by its MachineDeployment. While
		// it stands, as where the portal may not delete it, they stay after the edit and make no room. Here the row is
		// older than a scale-down of w to 1: an edit of w to 5 adds 4 workers next to the 4 that stay.
		{name: "a removed group's workers whose MachineDeployment stands stay: stale row of 5, 1 worker of w + 4 of the group, an edit of w to 5 is 9 servers at a limit of 5",
			seed: leftovers, mds: standing, row: cluster(5, 5), quota: map[string]any{"servers": 5}, to: 5, wantLimit: "servers",
			wantText: "5 in use, 4 requested, limit 5"},
		{name: "and 9 root disks of 30 GiB at a limit of 150",
			seed: leftovers, mds: standing, row: cluster(5, 5), quota: map[string]any{"diskGb": 150}, to: 5, wantLimit: "diskGb"},
		{name: "and an edit of w to 4 is 8 servers",
			seed: leftovers, mds: standing, row: cluster(5, 5), quota: map[string]any{"servers": 5}, to: 4, wantLimit: "servers"},
		{name: "and the edit of w to 5 fits a limit of 9",
			seed: leftovers, mds: standing, row: cluster(5, 5), quota: map[string]any{"servers": 9, "diskGb": 270}, to: 5},
		// With an up-to-date row the same edit was refused before this check, with the same answer: the row's replicas
		// already asked for the 4 workers it adds. A removed group's object being deleted is how the old count saw them.
		{name: "with an up-to-date row (w 1 and 1 replica) the edit of w to 5 answers the same 409",
			seed: leftovers, mds: standing, row: cluster(1, 1), quota: map[string]any{"servers": 5}, to: 5, wantLimit: "servers",
			wantText: "5 in use, 4 requested, limit 5"},
		{name: "and so it does with the object being deleted, as the count before this check saw every worker",
			seed: leftovers, mds: []map[string]any{object("w", false), object("gone", true)}, row: cluster(1, 1), quota: map[string]any{"servers": 5}, to: 5,
			wantLimit: "servers", wantText: "5 in use, 4 requested, limit 5"},
		// While a scale-up is still cloning, the workers that are no servers yet are asked for again: an edit that adds
		// no workers is refused when the project holds the removed group's workers.
		{name: "a scale-up of w to 3 still cloning (1 worker a server) next to 4 workers that stay: an edit of w to 3 asks for 2",
			seed: leftovers, mds: standing, row: cluster(3, 3), quota: map[string]any{"servers": 5}, to: 3, wantLimit: "servers",
			wantText: "5 in use, 2 requested, limit 5"},
		{name: "a worker is its longer object's: 4 workers of a removed group w-n1 on node n1 are not w's",
			seed: func(p string) {
				seedWorkers(t, rows, p, "pc-c-1-w", 100, 1, 30)
				seedWorkers(t, rows, p, "pc-c-1-w-n1", 300, 4, 30)
			},
			mds: []map[string]any{object("w", false), object("w-n1", false)}, row: cluster(5, 5), quota: map[string]any{"servers": 5}, to: 5, wantLimit: "servers"},
		// Once the object is being deleted or gone, its workers leave and count like the cluster's own. One group has
		// taken the place of another: the old workers go while the new ones are no servers yet, and an edit that changes
		// nothing passes, as before.
		{name: "after a group swap the removed group's object is being deleted: 1 worker of w + 4 old ones, an edit of w to 5 that changes nothing passes at 5",
			seed: leftovers, mds: []map[string]any{object("w", false), object("gone", true)}, row: cluster(5, 5),
			quota: map[string]any{"servers": 5, "vcpus": 10, "ramMb": 10240, "diskGb": 150}, to: 5},
		{name: "and a scale-down of w to 4 passes",
			seed: leftovers, mds: []map[string]any{object("w", false), object("gone", true)}, row: cluster(5, 5),
			quota: map[string]any{"servers": 5, "diskGb": 150}, to: 4},
		{name: "and with the object gone the edit that changes nothing passes too",
			seed: leftovers, mds: []map[string]any{object("w", false)}, row: cluster(5, 5), quota: map[string]any{"servers": 5, "diskGb": 150}, to: 5},
		// A group the edit removes is on the row, and its workers stand in for the cluster's own: a swap of its 4 workers
		// for 4 more of w passes at the limit. They leave with the edit's delete of its object, which runs after this
		// check; where that delete is refused (an older ClusterRole) they stay and the project ends at 9.
		{name: "a group the edit removes stands in for the cluster's workers: row w 1 and gone 4, an edit to w 5 passes at 5",
			seed: leftovers, mds: standing, row: &cloud.CloudResource{ExternalID: "pc-c-1", Data: map[string]any{"cluster": map[string]any{"node_groups": []any{
				map[string]any{"name": "w", "flavor_id": "f", "count": float64(1), "replicas": float64(1), "root_volume_gib": float64(30)},
				map[string]any{"name": "gone", "flavor_id": "f", "count": float64(4), "replicas": float64(4), "root_volume_gib": float64(30)}}}}},
			quota: map[string]any{"servers": 5, "diskGb": 150}, to: 5},
		// An object that is not one of the cluster's node groups decides nothing: its workers count as the cluster's.
		{name: "an object of another cluster named like the removed group's decides nothing",
			seed: leftovers, mds: []map[string]any{object("w", false), relabel(object("gone", false), "cluster.x-k8s.io/cluster-name", "pc-c-2")},
			row: cluster(5, 5), quota: map[string]any{"servers": 5}, to: 5},
		{name: "nor does one with no node group label",
			seed: leftovers, mds: []map[string]any{object("w", false), relabel(object("gone", false), "proxcloud.io/node-group", "")},
			row: cluster(5, 5), quota: map[string]any{"servers": 5}, to: 5},
		// A sibling cluster's requested workers count before their rows exist (#1043): the workers its live values ask
		// for less the worker rows of it the project holds. Here pc-c-2 asked for 4 workers, none has a row yet, and
		// this cluster's edit from 1 to 2 is 5 in use + 1 requested.
		{name: "a sibling's requested workers count before their rows: 1 + 4 asked by pc-c-2, an edit to 2 fits 6",
			seed: func(p string) { seedWorkers(t, rows, p, "pc-c-1-w", 100, 1, 30) },
			row:  cluster(1, 1), quota: map[string]any{"servers": 6}, to: 2,
			apps: func(p string) []map[string]any {
				return []map[string]any{siblingApp(p, "pc-c-2", appGroup(4, 2, 2048, 30))}
			}},
		{name: "and an edit to 2 is refused at a limit of 5: 5 in use, 1 requested, limit 5",
			seed: func(p string) { seedWorkers(t, rows, p, "pc-c-1-w", 100, 1, 30) },
			row:  cluster(1, 1), quota: map[string]any{"servers": 5}, to: 2, wantLimit: "servers",
			wantText: "5 in use, 1 requested, limit 5",
			apps: func(p string) []map[string]any {
				return []map[string]any{siblingApp(p, "pc-c-2", appGroup(4, 2, 2048, 30))}
			}},
		// The sibling's worker rows that exist make room: 4 asked, 3 recorded is one more. Its 3 rows are in the
		// usage already, so 2 + 3 rows and one gap is 6 in use, and an edit from 2 to 3 asks 1 more.
		{name: "a sibling's recorded workers make room: pc-c-2 asked 4 and has 3 rows, 6 in use + 1 requested fits 7",
			seed: func(p string) {
				seedWorkers(t, rows, p, "pc-c-1-w", 100, 2, 30)
				seedWorkers(t, rows, p, "pc-c-2-w", 200, 3, 30)
			},
			row: cluster(2, 2), quota: map[string]any{"servers": 7}, to: 3,
			apps: func(p string) []map[string]any {
				return []map[string]any{siblingApp(p, "pc-c-2", appGroup(4, 2, 2048, 30))}
			}},
		{name: "and one that is more than its rows is refused at a limit of 6: 6 in use, 1 requested, limit 6",
			seed: func(p string) {
				seedWorkers(t, rows, p, "pc-c-1-w", 100, 2, 30)
				seedWorkers(t, rows, p, "pc-c-2-w", 200, 3, 30)
			},
			row: cluster(2, 2), quota: map[string]any{"servers": 6}, to: 3, wantLimit: "servers",
			wantText: "6 in use, 1 requested, limit 6",
			apps: func(p string) []map[string]any {
				return []map[string]any{siblingApp(p, "pc-c-2", appGroup(4, 2, 2048, 30))}
			}},
		// The sizes follow the values: vcpus, memory and root disk. 1 worker of f in use, 4 asked by pc-c-2.
		{name: "a sibling's requested vcpus count: 2 + 8 in use, 2 asked, limit 10",
			seed: func(p string) { seedWorkers(t, rows, p, "pc-c-1-w", 100, 1, 30) },
			row:  cluster(1, 1), quota: map[string]any{"vcpus": 10}, to: 2, wantLimit: "vcpus",
			wantText: "10 in use, 2 requested, limit 10",
			apps: func(p string) []map[string]any {
				return []map[string]any{siblingApp(p, "pc-c-2", appGroup(4, 2, 2048, 30))}
			}},
		{name: "and its memory: 2048 + 8192 in use, 2048 asked, limit 10240",
			seed: func(p string) { seedWorkers(t, rows, p, "pc-c-1-w", 100, 1, 30) },
			row:  cluster(1, 1), quota: map[string]any{"ramMb": 10240}, to: 2, wantLimit: "ramMb",
			wantText: "10240 in use, 2048 requested, limit 10240",
			apps: func(p string) []map[string]any {
				return []map[string]any{siblingApp(p, "pc-c-2", appGroup(4, 2, 2048, 30))}
			}},
		{name: "and its disks are counted from the values' root size: 30 + 120 in use, 30 asked, limit 150",
			seed: func(p string) { seedWorkers(t, rows, p, "pc-c-1-w", 100, 1, 30) },
			row:  cluster(1, 1), quota: map[string]any{"diskGb": 150}, to: 2, wantLimit: "diskGb",
			wantText: "150 in use, 30 requested, limit 150",
			apps: func(p string) []map[string]any {
				return []map[string]any{siblingApp(p, "pc-c-2", appGroup(4, 2, 2048, 30))}
			}},
		// The cluster being edited is not its own sibling: its old values are what the worker rows and prev speak for.
		{name: "the cluster's own old values are no sibling: an edit from 2 to 3 fits 3 though its own values ask 2",
			seed: func(p string) { seedWorkers(t, rows, p, "pc-c-1-w", 100, 2, 30) },
			row:  cluster(2, 2), quota: map[string]any{"servers": 3}, to: 3,
			apps: func(p string) []map[string]any {
				return []map[string]any{siblingApp(p, "pc-c-1", appGroup(2, 2, 2048, 30))}
			}},
		// An Application of another project runs in another pool and is no sibling.
		{name: "a cluster of another project is no sibling",
			seed: func(p string) { seedWorkers(t, rows, p, "pc-c-1-w", 100, 2, 30) },
			row:  cluster(2, 2), quota: map[string]any{"servers": 3}, to: 3,
			apps: func(p string) []map[string]any {
				other := siblingApp(p, "pc-c-9", appGroup(4, 2, 2048, 30))
				other["metadata"].(map[string]any)["labels"].(map[string]any)[kamaji.LabelProject] = "p-other"
				other["spec"].(map[string]any)["source"].(map[string]any)["helm"].(map[string]any)["valuesObject"].(map[string]any)["proxmox"].(map[string]any)["pool"] = "pc-p-other"
				return []map[string]any{other}
			}},
		// An Application on another Proxmox provider bound to the same project runs in another pool: no sibling.
		{name: "a sibling in another pool of the project is no sibling",
			seed: func(p string) { seedWorkers(t, rows, p, "pc-c-1-w", 100, 2, 30) },
			row:  cluster(2, 2), quota: map[string]any{"servers": 3}, to: 3,
			apps: func(p string) []map[string]any {
				other := siblingApp(p, "pc-c-9", appGroup(4, 2, 2048, 30))
				other["spec"].(map[string]any)["source"].(map[string]any)["helm"].(map[string]any)["valuesObject"].(map[string]any)["proxmox"].(map[string]any)["pool"] = "pc-other"
				return []map[string]any{other}
			}},
		// Two siblings add up: 2 asked each, none recorded, is 4.
		{name: "two siblings' requests add up: pc-c-2 and pc-c-3 each asked 2, 1 + 4 in use, an edit to 2 fits 6",
			seed: func(p string) { seedWorkers(t, rows, p, "pc-c-1-w", 100, 1, 30) },
			row:  cluster(1, 1), quota: map[string]any{"servers": 6}, to: 2,
			apps: func(p string) []map[string]any {
				return []map[string]any{siblingApp(p, "pc-c-2", appGroup(2, 2, 2048, 30)), siblingApp(p, "pc-c-3", appGroup(2, 2, 2048, 30))}
			}},
		{name: "...and not a limit of 5",
			seed: func(p string) { seedWorkers(t, rows, p, "pc-c-1-w", 100, 1, 30) },
			row:  cluster(1, 1), quota: map[string]any{"servers": 5}, to: 2, wantLimit: "servers",
			wantText: "5 in use, 1 requested, limit 5",
			apps: func(p string) []map[string]any {
				return []map[string]any{siblingApp(p, "pc-c-2", appGroup(2, 2, 2048, 30)), siblingApp(p, "pc-c-3", appGroup(2, 2, 2048, 30))}
			}},
	} {
		t.Run(c.name, func(t *testing.T) {
			projectID := fmt.Sprintf("p-%x", md5.Sum([]byte(c.name)))
			c.seed(projectID)
			var apps []map[string]any
			if c.apps != nil {
				apps = c.apps(projectID)
			}
			_, err := h.KamajiCheckNodeGroups(ctx, &project.Project{ID: projectID, Quota: c.quota}, compute, d, mgmtApps(apps, c.mds...), c.row,
				[]kamaji.NodeGroup{{Name: "w", FlavorID: cmp.Or(c.flavor, "f"), Count: c.to}})
			if c.wantLimit == "" {
				if err != nil {
					t.Errorf("the edit to %d workers was refused: %v", c.to, err)
				}
				return
			}
			var he *httpx.HTTPError
			if !errors.As(err, &he) || he.Status != http.StatusConflict || !strings.Contains(he.Error(), "Quota exceeded for "+c.wantLimit+": "+c.wantText) {
				t.Errorf("the edit to %d workers answered %v, want 409 Quota exceeded for %s: %s", c.to, err, c.wantLimit, c.wantText)
			}
		})
	}
}

// An edit to more workers than the node groups' count reads the usage, the held reservations with it, where it asked
// for nothing before. When that read fails the edit is refused like every edit that asks for something: 503, not a
// pass. An edit to the count reads nothing and passes.
func TestNodeGroupEditOverTheCountFailsClosedWithoutTheUsage(t *testing.T) {
	ctx := context.Background()
	db := freshPG(t)
	flavors := pveflavor.New(db)
	for slug, vcpus := range map[string]int{"f": 2, "larger": 4} {
		if err := flavors.Save(ctx, &pveflavor.Flavor{Slug: slug, VCPUs: vcpus, RAMMb: 2048, DiskGb: 20, Active: true}); err != nil {
			t.Fatal(err)
		}
	}
	rows := cloud.NewRepo(db)
	h := project.NewHandler(project.NewService(project.NewRepo(db), nil, nil, nil, nil), nil, nil, nil, nil, nil, rows, externalservice.NewService(externalservice.NewRepo(db), nil), nil, nil, "")
	h.SetPVEFlavors(flavors)
	closed, err := pgdoc.Connect(ctx, pgBase)
	if err != nil {
		t.Fatal(err)
	}
	h.SetPVEReservations(project.NewPVEReservationRepo(closed))
	closed.Close(ctx)
	seedWorkers(t, rows, "p1", "pc-c-1-w", 100, 4, 30)
	row := &cloud.CloudResource{ExternalID: "pc-c-1", Data: map[string]any{"cluster": map[string]any{"node_groups": []any{map[string]any{
		"name": "w", "flavor_id": "f", "count": float64(3), "replicas": float64(4), "root_volume_gib": float64(30)}}}}}
	ks := mgmt()
	flavor := "f"
	edit := func(to int) error {
		_, err := h.KamajiCheckNodeGroups(ctx, &project.Project{ID: "p1", Quota: map[string]any{"servers": 10}},
			&externalservice.ExternalService{ID: "svc", Config: map[string]any{"provider": "proxmox"}}, kamaji.ClusterDefaults{RootVolumeGiB: 30}, ks, row,
			[]kamaji.NodeGroup{{Name: "w", FlavorID: flavor, Count: to}})
		return err
	}
	if err := edit(3); err != nil {
		t.Errorf("the edit to the count of 3 was refused: %v", err)
	}
	flavor = "larger"
	if err := edit(3); err != nil {
		t.Errorf("the edit that raises the vCPUs alone, which have no limit, was refused: %v", err)
	}
	flavor = "f"
	var he *httpx.HTTPError
	if err := edit(4); !errors.As(err, &he) || he.Status != http.StatusServiceUnavailable {
		t.Errorf("the edit to 4 answered %v, want 503 Quota usage is temporarily unavailable", err)
	}
	// An edit under a limit reads the cluster's MachineDeployments too: when the management cluster does not answer,
	// the edit to the count is refused the same way.
	ks = kamaji.NewWithAPI(&mdKube{err: errors.New("connection refused")}, kamaji.Config{}, "k8s")
	if err := edit(3); !errors.As(err, &he) || he.Status != http.StatusServiceUnavailable {
		t.Errorf("the edit to 3 without the MachineDeployments answered %v, want 503 Quota usage is temporarily unavailable", err)
	}
}

// pruneKube is a management cluster with the Application of cluster pc-c-a (project p1) and the MachineDeployments of
// its namespace. It does what the API server does and nothing of the sync controller: a MachineDeployment that left
// the values stays until something deletes it. The label selector is not applied, so the caller's own comparison of
// the labels is what the test sees. forbid: the service account has no delete on MachineDeployments (an older
// ClusterRole).
type pruneKube struct {
	kamaji.K8sAPI
	mu      sync.Mutex
	app     map[string]any
	mds     []map[string]any
	crs     map[string][]map[string]any // plural → objects (ListCRs)
	deleted []string
	forbid  bool
}

func (k *pruneKube) GetApplication(_ context.Context, _, name string) (map[string]any, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if name != "pc-c-a" {
		return nil, nil
	}
	return k.app, nil
}
func (k *pruneKube) ListApplications(context.Context, string, string) ([]map[string]any, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	return []map[string]any{k.app}, nil
}
func (k *pruneKube) ApplyApplication(_ context.Context, app map[string]any) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.app = app
	return nil
}
func (k *pruneKube) SecretAnnotations(context.Context, string, string) (map[string]string, error) {
	return nil, nil // made before the Proxmox provider was recorded
}
func (k *pruneKube) GetTenantControlPlane(context.Context, string, string) (map[string]any, error) {
	return nil, nil
}
func (k *pruneKube) ListTenantControlPlanes(context.Context, string, string) ([]map[string]any, error) {
	return nil, nil
}
func (k *pruneKube) ListCRs(_ context.Context, _, _, plural, _, _ string) ([]map[string]any, error) {
	return k.crs[plural], nil
}
func (k *pruneKube) ListMachineDeployments(_ context.Context, ns, _ string) ([]map[string]any, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if ns != "pc-p1" {
		return nil, nil
	}
	return append([]map[string]any(nil), k.mds...), nil
}
func (k *pruneKube) DeleteCR(_ context.Context, _, _, plural, ns, name string) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.forbid {
		return &kamajik8s.APIError{Status: http.StatusForbidden, Message: `machinedeployments.cluster.x-k8s.io "` + name + `" is forbidden`}
	}
	k.deleted = append(k.deleted, plural+":"+ns+"/"+name)
	k.mds = slices.DeleteFunc(k.mds, func(md map[string]any) bool { return md["metadata"].(map[string]any)["name"] == name })
	return nil
}
func (k *pruneKube) gone() string {
	k.mu.Lock()
	defer k.mu.Unlock()
	return strings.Join(k.deleted, ",")
}

// set is the sync controller and Cluster API at work: md, made when it is not there, asks for replicas workers and
// has ready of them ready (JSON numbers, as the API server answers them).
func (k *pruneKube) set(md map[string]any, replicas, ready int) {
	k.mu.Lock()
	defer k.mu.Unlock()
	md["spec"] = map[string]any{"replicas": float64(replicas)}
	md["status"] = map[string]any{"replicas": float64(replicas), "readyReplicas": float64(ready)}
	name := md["metadata"].(map[string]any)["name"]
	k.mds = append(slices.DeleteFunc(k.mds, func(o map[string]any) bool { return o["metadata"].(map[string]any)["name"] == name }), md)
}

// A node group that leaves the cluster's values must lose its MachineDeployment, and the portal has to delete it:
// Cluster API puts an owner reference (the Cluster) on every MachineDeployment, and the sync controller does not prune
// an owned object that left the manifests. Until the cluster was deleted the removed group's workers stayed, and were
// billed (#667). Through the route: SET_NODE_GROUPS and UPGRADE delete every MachineDeployment of the cluster that the
// new values do not render (one per group and per image pin, <cluster>-<group>-<node>), nothing else, and answer as
// before when the delete is refused.
//
// A group the values still hold keeps the object the values no longer render until its workers on the other nodes are
// ready: an upgrade to a version whose image is on another node deleted the group's only MachineDeployment with the
// answer, and the group had no worker until the new ones had joined. The object goes with no request of the tenant,
// at the services sync or at a read of the cluster, once the replacements are ready.
func TestNodeGroupEditDeletesTheMachineDeploymentsItNoLongerRenders(t *testing.T) {
	ctx := context.Background()
	db := freshPG(t)
	flavors := pveflavor.New(db)
	if err := flavors.Save(ctx, &pveflavor.Flavor{Slug: "f", VCPUs: 2, RAMMb: 2048, DiskGb: 20, Active: true}); err != nil {
		t.Fatal(err)
	}
	md := func(name string, labels map[string]any) map[string]any {
		return map[string]any{"metadata": map[string]any{"name": name, "namespace": "pc-p1", "labels": labels,
			"annotations":     map[string]any{"argocd.argoproj.io/tracking-id": "pc-c-a:cluster.x-k8s.io/MachineDeployment:pc-p1/" + name},
			"ownerReferences": []any{map[string]any{"apiVersion": "cluster.x-k8s.io/v1beta2", "kind": "Cluster", "name": "pc-c-a"}}}}
	}
	of := func(cluster, group string) map[string]any {
		return map[string]any{"cluster.x-k8s.io/cluster-name": cluster, "proxcloud.io/node-group": group}
	}
	group := func(name, image string, count int) map[string]any {
		return map[string]any{"name": name, "machineFlavor": "f", "machineImageId": image, "machineCount": count,
			"machineRootVolume": map[string]any{"diskSize": 30}}
	}
	kube := &pruneKube{
		// Chart 0.1.12 reads no machinePlacement, so the edit asks Proxmox nothing. The group "workers" still has the
		// pin on pve2 that the provider's version matrix has dropped since, and an edit keeps it: only an upgrade moves
		// a group to another image. "batch" is the group the edit removes.
		app: map[string]any{
			"metadata": map[string]any{"name": "pc-c-a", "labels": map[string]any{
				kamaji.LabelManagedBy: kamaji.ManagedByValue, kamaji.LabelService: "k8s", kamaji.LabelProject: "p1"}},
			"spec": map[string]any{"source": map[string]any{"targetRevision": "0.1.12", "helm": map[string]any{"valuesObject": map[string]any{
				"kubernetesVersion": "1.35.10",
				"nodeGroups":        []any{group("workers", "pve1=9200,pve2=9201", 2), group("batch", "pve1=9200", 1)},
			}}}},
		},
		mds: []map[string]any{
			md("pc-c-b-batch-pve1", of("pc-c-b", "batch")),                                      // another cluster of the namespace
			md("pc-c-a-byhand-pve1", map[string]any{"cluster.x-k8s.io/cluster-name": "pc-c-a"}), // no node-group label: not the chart's
			md("pc-c-a-nolabels-pve1", map[string]any{}),
		},
	}
	// One ready worker on each node of "workers", one of "batch".
	kube.set(md("pc-c-a-workers-pve1", of("pc-c-a", "workers")), 1, 1)
	kube.set(md("pc-c-a-workers-pve2", of("pc-c-a", "workers")), 1, 1)
	kube.set(md("pc-c-a-batch-pve1", of("pc-c-a", "batch")), 1, 1)

	orgRepo, billingRepo, users, cloudRepo := org.NewRepo(db), billing.NewRepo(db), user.NewRepo(db), cloud.NewRepo(db)
	esSvc := externalservice.NewService(externalservice.NewRepo(db), textcrypt.New("test-key"))
	ph := project.NewHandler(project.NewService(project.NewRepo(db), orgRepo, billingRepo, users, nil), project.NewPolicy(org.NewPolicy(orgRepo)),
		org.NewService(orgRepo, billingRepo, nil), users, audit.NewService(audit.NewRepo(db), slog.Default()), billingRepo, cloudRepo, esSvc, nil, nil, "r1")
	ph.SetPVEFlavors(flavors)
	kamajiFor := func(es *externalservice.ExternalService) (*kamaji.Service, error) {
		return kamaji.NewWithAPI(kube, es.KamajiConfig(), es.ID), nil
	}
	ph.SetKamaji(kamajiFor)
	router := chi.NewRouter()
	ph.Routes(router)

	const owner = "owner-sub"
	for coll, docs := range map[string][]pgdoc.M{
		"users":                {{"sub": owner, "email": "o@example.org"}},
		"organization":         {{"_id": "o1", "name": "o", "billingProfileId": "bp1"}},
		"organization_members": {{"organizationId": "o1", "sub": owner, "roles": []string{"OWNER"}}},
		"externalService": {
			{"_id": "pve", "name": "pve", "type": externalservice.TypeCloud, "status": externalservice.StatusPublic,
				"config": pgdoc.M{"provider": "proxmox", "regions": pgdoc.M{"r1": pgdoc.M{}}}},
			// 1.36.6 has its image on pve2 only: the upgrade moves the group's pin off pve1. 1.37.2 moves it back.
			{"_id": "k8s", "name": "k8s", "type": externalservice.TypeCloud, "status": externalservice.StatusPublic, "config": pgdoc.M{
				"provider": "kamaji", "region": "r1", "cluster": pgdoc.M{"versions": pgdoc.M{"1.35.10": "pve1=9200", "1.36.6": "pve2=9300", "1.37.2": "pve1=9400"}}}},
		},
		"project": {{"_id": "p1", "name": "p", "status": project.StatusEnabled, "organizationId": "o1",
			"memberships": []pgdoc.M{{"sub": owner, "role": project.RoleOwner}},
			"services":    []any{pgdoc.M{"serviceId": "k8s", "provider": "kamaji", "region": "r1"}, pgdoc.M{"serviceId": "pve", "provider": "proxmox", "region": "r1"}}}},
		"cloudResource": {{"_id": "row-a", "serviceId": "k8s", "projectId": "p1", "region": "r1", "type": cloud.TypeKubernetesCluster,
			"externalId": "pc-c-a", "data": pgdoc.M{"name": "demo"}}},
	} {
		for _, d := range docs {
			mustInsert(t, db, coll, d)
		}
	}
	send := func(method, path, body string) (int, string) {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("x-service-id", "k8s")
		req.Header.Set("x-region-id", "r1")
		req = req.WithContext(httpx.WithRC(req.Context(), &httpx.RequestContext{Sub: owner}))
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w.Code, w.Body.String()
	}
	act := func(body string) (int, string) { return send(http.MethodPost, "/project/p1/cloud/row-a/action", body) }
	// The later passes, neither a change of the cluster: the services sync, and a tenant's read of the cluster.
	job := syncjob.New(project.NewRepo(db), esSvc, cloudRepo, nil).WithKamajiFactory(kamajiFor)
	runSync := func(what string) {
		t.Helper()
		if err := job.SyncOne(ctx, "p1", "k8s"); err != nil {
			t.Fatalf("%s: the services sync: %v", what, err)
		}
	}
	read := func(what string) {
		t.Helper()
		if code, body := send(http.MethodGet, "/project/p1/cloud/row-a", ""); code != http.StatusOK {
			t.Fatalf("%s: the read of the cluster: %d %s", what, code, body)
		}
	}
	workers := func(count int) string {
		return fmt.Sprintf(`{"action":"SET_NODE_GROUPS","data":{"nodeGroups":[{"name":"workers","flavorId":"f","count":%d,"rootVolumeGiB":30}]}}`, count)
	}
	const p = "machinedeployments:pc-p1/"
	gone := func(what, deleted string) {
		t.Helper()
		if kube.gone() != deleted {
			t.Fatalf("%s: the management cluster was asked to delete %q, want %q", what, kube.gone(), deleted)
		}
	}
	want := func(what string, code int, body, result, deleted string) {
		t.Helper()
		if code != http.StatusOK || !strings.Contains(body, `"`+result+`"`) {
			t.Fatalf("%s: %d %s, want 200 %s", what, code, body, result)
		}
		gone(what, deleted)
	}

	// An install whose ClusterRole is older than this delete: the edit that removes "batch" is answered as before,
	// nothing is deleted.
	kube.forbid = true
	code, body := act(workers(2))
	want("an edit whose delete is refused", code, body, "UPDATING", "")
	// The ClusterRole is brought up to date. What a removed group left is the edits' to delete, not a later pass's.
	kube.forbid = false
	runSync("after a refused delete")
	read("after a refused delete")
	gone("a removed group's leftover and a later pass", "")

	// The removed group goes at once, at the next edit. The kept group keeps its pin on pve2, so its object there is still
	// rendered, and no later pass takes it either.
	code, body = act(workers(2))
	want("a group removed", code, body, "UPDATING", p+"pc-c-a-batch-pve1")
	runSync("a group removed")
	read("a group removed")
	gone("a pin the version matrix has dropped", p+"pc-c-a-batch-pve1")

	// An upgrade to a version whose image is on pve2 only. The cluster's chart places nothing, so nothing checks room
	// on pve2. The group's MachineDeployment on pve1 stays, with its worker: the answer is the same.
	code, body = act(`{"action":"UPGRADE","data":{"version":"1.36.6"}}`)
	want("an upgrade that moves a group to another node", code, body, "UPGRADING", p+"pc-c-a-batch-pve1")
	// The sync controller asks for the second worker on pve2; both are replaced there and join one after the other.
	for _, ready := range []int{0, 1} {
		kube.set(md("pc-c-a-workers-pve2", of("pc-c-a", "workers")), 2, ready)
		runSync("the new node is not ready")
		read("the new node is not ready")
		gone(fmt.Sprintf("%d of 2 new workers ready", ready), p+"pc-c-a-batch-pve1")
	}
	// Both are ready: a read of the cluster deletes the old object. The tenant sent no change.
	kube.set(md("pc-c-a-workers-pve2", of("pc-c-a", "workers")), 2, 2)
	read("the new node is ready")
	gone("the new node is ready", p+"pc-c-a-batch-pve1,"+p+"pc-c-a-workers-pve1")

	// One request that removes a group's leftover and moves another group: an earlier removal left "batch" behind,
	// and 1.37.2 has its image on pve1 only. The leftover goes with the answer, the moved group's object stays.
	kube.set(md("pc-c-a-batch-pve1", of("pc-c-a", "batch")), 1, 1)
	code, body = act(`{"action":"UPGRADE","data":{"version":"1.37.2"}}`)
	const upTo = p + "pc-c-a-batch-pve1," + p + "pc-c-a-workers-pve1," + p + "pc-c-a-batch-pve1"
	want("an upgrade that moves one group, with another group's leftover", code, body, "UPGRADING", upTo)

	// A scale-down on the node the group is on changes no name: nothing to delete, and the old object still waits.
	code, body = act(workers(1))
	want("a scale-down", code, body, "UPDATING", upTo)
	// One ready worker on pve1 is all the group asks for now: the sync deletes the object on pve2.
	kube.set(md("pc-c-a-workers-pve1", of("pc-c-a", "workers")), 1, 1)
	runSync("the smaller group is ready")
	gone("the smaller group is ready", upTo+","+p+"pc-c-a-workers-pve2")
	if left := len(kube.mds); left != 4 {
		t.Errorf("%d MachineDeployments left, want the 3 that are not this cluster's node groups and the group's one", left)
	}

	// The operator corrects the image of 1.37.2. The group keeps the one it has as long as a machine of it came up, and
	// takes the corrected one when none did.
	if _, err := db.C("externalService").SetByID(ctx, "k8s", pgdoc.M{"config.cluster.versions": pgdoc.M{"1.37.2": "pve1=9401"}}, nil); err != nil {
		t.Fatal(err)
	}
	worker := map[string]any{"metadata": map[string]any{"name": "w1", "labels": of("pc-c-a", "workers")},
		"spec": map[string]any{"infrastructureRef": map[string]any{"name": "w1"}}, "status": map[string]any{"nodeRef": map[string]any{"name": "w1"}}}
	kube.crs = map[string][]map[string]any{"machines": {worker}, "proxmoxmachines": {{"metadata": map[string]any{"name": "w1"},
		"spec": map[string]any{"sourceNode": "pve1", "templateID": float64(9400)}}}}
	for _, image := range []string{"pve1=9400", "pve1=9401"} {
		if code, body = act(workers(1)); code != http.StatusOK {
			t.Fatalf("an edit after the image was corrected: %d %s", code, body)
		}
		values := kube.app["spec"].(map[string]any)["source"].(map[string]any)["helm"].(map[string]any)["valuesObject"].(map[string]any)
		if got := kamaji.GroupPlacements(values)[0].Image; got != image {
			t.Errorf("the group has image %q, want %q", got, image)
		}
		worker["status"] = map[string]any{"phase": "Provisioned"}
	}
}
