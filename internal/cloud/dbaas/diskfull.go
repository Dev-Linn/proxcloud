package dbaas

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/mutex-solutions/proxcloud/internal/cloud/kamajik8s"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
)

// diskfull.go: a CloudNativePG database (postgresql, and the backend of ferretdb) whose disk is full, and what keeps an
// instance that cannot follow from filling it.

// phaseDiskFull is the phase of a Cluster of which an instance has no room for its next log file (CloudNativePG 1.30.2,
// cluster_controller.go, ensureNoFailoverOnFullDisk). The operator returns there, before it looks at the volumes: a new
// spec.storage.size reaches no volume claim until somebody enlarges the claims.
const phaseDiskFull = "Not enough disk space"

const diskFullMessage = "The disk is full. Grow the storage, and the database goes on by itself, usually within a few minutes."

func diskFull(c map[string]any) bool { return digStr(c, "status", "phase") == phaseDiskFull }

// slotLimitParam bounds the log PostgreSQL keeps for an instance that does not read it. Without it the log grows until
// the primary's disk is full and the primary stops too. Only a database with backups has it (ArchivesWAL): without them an
// instance that lost its place cannot catch up, and it stays Ready with old data, so a failover to it could lose every
// write since. A full disk is the smaller harm, because it can grow.
const slotLimitParam = "max_slot_wal_keep_size"

// SlotWALLimit is max_slot_wal_keep_size for a volume of size ("20Gi"): a quarter of it, and not under the 512 MB that
// CloudNativePG keeps anyway (wal_keep_size). "" for a size that is not in whole Gi. The database chart computes the
// same (_helpers.tpl, database-cluster.cnpgParameters); TestChartLimitsTheLogKeptForAReplica compares them.
func SlotWALLimit(size string) string {
	number, ok := strings.CutSuffix(size, "Gi")
	gi, err := strconv.Atoi(number)
	if !ok || err != nil || gi < 1 {
		return ""
	}
	return fmt.Sprintf("%dMB", max(512, gi*256))
}

// cnpgCluster reads the Cluster of a database, nil when there is none.
func (s *Service) cnpgCluster(ctx context.Context, ns, engine, dbID string) (map[string]any, error) {
	clusters, err := s.api.ListCRs(ctx, "postgresql.cnpg.io", "v1", "clusters", ns, "")
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(clusters, func(c map[string]any) bool { return digStr(c, "metadata", "name") == cnpgClusterName(engine, dbID) })
	if i < 0 {
		return nil, nil
	}
	return clusters[i], nil
}

// ArchivesWAL reports that a Cluster sends its log to a backup store, from which an instance that lost its place at the
// primary reads on.
func ArchivesWAL(c map[string]any) bool {
	plugins, _ := dig(c, "spec", "plugins").([]any)
	return slices.ContainsFunc(plugins, func(p any) bool {
		plugin, _ := p.(map[string]any)
		return plugin["isWALArchiver"] == true
	})
}

// slotLimitChart is the first database chart that sets max_slot_wal_keep_size (cnpgParameters).
var slotLimitChart = []int{0, 6, 4}

// chartSlotLimit is the max_slot_wal_keep_size that the chart renders for a database, "" when it renders none.
func chartSlotLimit(app map[string]any) string {
	values := appValues(app)
	backup, _ := values["backup"].(map[string]any)
	backsUp := backup["enabled"] == true && digStr(backup, "s3", "bucket") != "" && digStr(backup, "s3", "endpoint") != "" // database-cluster.backupEnabled
	if engine := digStr(values, "engine"); engine != EnginePostgreSQL && engine != EngineFerretDB || intAt(values, "instances") < 2 || !backsUp ||
		!chartAtLeast(digStr(app, "spec", "source", "targetRevision"), slotLimitChart) {
		return ""
	}
	storage, _ := values["storage"].(map[string]any)
	return SlotWALLimit(fmt.Sprintf("%dGi", intAt(storage, "sizeGi")))
}

// mysqlGrowthChart is the first database chart that lets the operator of MySQL enlarge volumes (enableVolumeExpansion).
var mysqlGrowthChart = []int{0, 6, 4}

// volumesStay refuses a new size that would be stored and billed and never reach the volumes: Percona's operator enlarges
// none before mysqlGrowthChart.
func volumesStay(app map[string]any) error {
	if digStr(appValues(app), "engine") != EngineMySQL || chartAtLeast(digStr(app, "spec", "source", "targetRevision"), mysqlGrowthChart) {
		return nil
	}
	return conflict("The volumes of this MySQL database cannot grow on its database chart, so nothing was changed. Ask your platform operator to move the database to chart 0.6.4 or later first")
}

// volumeClaim is the volume claim of one instance: the GiB it asks for, and the GiB its volume has.
type volumeClaim struct {
	name       string
	asked, has int
}

// ResizeStorage serves RESIZE_STORAGE: grow-only, against the live values, because a volume cannot shrink. The operator
// enlarges the volumes of a database that runs. For one that waits with a full disk it does not, so its claims are
// enlarged here, in this order: the cluster is asked whether it would (a refusal then changes nothing), the size is
// stored, and the claims grow. So no claim is ever larger than the size that is stored and billed, whatever stops this
// in between, and what is left behind heals: the operator does it once the database runs, the autoscale tick does it,
// and so does the same size sent again, which is taken while a claim is still smaller.
func (s *Service) ResizeStorage(ctx context.Context, projectID, dbID string, sizeGi int) error {
	app, err := s.api.GetApplication(ctx, s.cfg.ArgoNamespace, dbID)
	if err != nil {
		return err
	}
	stored, _ := appValues(app)["storage"].(map[string]any)
	engine := digStr(appValues(app), "engine")
	has, ns, cluster := intAt(stored, "sizeGi"), NamespaceFor(projectID), cnpgClusterName(engine, dbID)
	var claims []volumeClaim
	if app != nil && managedBy(app) && dig(app, "metadata", "deletionTimestamp") == nil && has > 0 && sizeGi >= has {
		if claims, err = s.fullClaims(ctx, projectID, dbID, engine); err != nil {
			return growRefusal(err)
		}
		if claims != nil && sizeGi == has && !slices.ContainsFunc(claims, func(c volumeClaim) bool { return c.asked < sizeGi }) {
			return conflict(fmt.Sprintf("Choose a larger size. The volumes of this database have %d GiB already, or are being enlarged to it: if you grew it just now, wait a few minutes first", has))
		}
		if err := s.growClaims(ctx, ns, cluster, claims, sizeGi, true); err != nil {
			slog.WarnContext(ctx, "dbaas: a full volume cannot be enlarged", "database", dbID, "error", err)
			return growRefusal(err)
		}
	}
	if claims == nil || sizeGi > has {
		if err := s.PatchDatabaseApp(ctx, dbID, func(app map[string]any) error {
			storage, _ := appValues(app)["storage"].(map[string]any)
			if storage == nil {
				return fmt.Errorf("dbaas: database %s: values carry no storage block", dbID)
			}
			if has := intAt(storage, "sizeGi"); sizeGi <= has {
				return httpx.BadRequest(fmt.Sprintf("storage can only grow (currently %d GiB)", has))
			}
			if err := volumesStay(app); err != nil {
				return err
			}
			held := holdForImage(app, claims != nil)
			storage["sizeGi"] = sizeGi
			return held()
		}); err != nil {
			return err
		}
	}
	// The size is stored: a caller who goes away does not stop the rest.
	if err := s.growClaims(context.WithoutCancel(ctx), ns, cluster, claims, sizeGi, false); err != nil {
		slog.WarnContext(ctx, "dbaas: a full volume was not enlarged to the stored size", "database", dbID, "size_gib", sizeGi, "error", err)
		return conflict(fmt.Sprintf("The new size of %d GiB is stored, and not every volume of this database was enlarged to it yet. If the disk is still full in a few minutes, send %d GiB again", sizeGi, sizeGi))
	}
	return nil
}

// fullClaims is the volume claim of every instance of a database that waits with a full disk; nil for every other
// database, whose volumes are its operator's. A claim that is not there, or is not this database's, is a refusal: what is
// not known to have grown is not called grown. CloudNativePG lists the instances by their claims in the reconcile
// that finds the disk full, so that ends by itself.
func (s *Service) fullClaims(ctx context.Context, projectID, dbID, engine string) ([]volumeClaim, error) {
	if engine != EnginePostgreSQL && engine != EngineFerretDB {
		return nil, nil
	}
	ns, cluster := NamespaceFor(projectID), cnpgClusterName(engine, dbID)
	c, err := s.cnpgCluster(ctx, ns, engine, dbID)
	if err != nil || !diskFull(c) {
		return nil, err
	}
	var claims []volumeClaim
	for _, name := range instanceNames(c) {
		claim, _, err := s.instanceClaim(ctx, ns, name, cluster)
		if err != nil {
			return nil, err
		}
		claims = append(claims, claim)
	}
	if len(claims) == 0 {
		return nil, errClaimsUnknown
	}
	return claims, nil
}

var errClaimsUnknown = conflict("The disk of this database is full, and its volumes cannot all be read right now, so nothing was changed. Try again in a minute. If this stays, ask your platform operator")

func (s *Service) instanceClaim(ctx context.Context, ns, name, cluster string) (claim volumeClaim, revision string, err error) {
	pvc, err := s.api.GetCore(ctx, "persistentvolumeclaims", ns, name)
	if err != nil {
		return claim, "", err
	}
	asked, err := parseMemGiQty(digStr(pvc, "spec", "resources", "requests", "storage"))
	if err != nil || digStr(pvc, "metadata", "labels", "cnpg.io/cluster") != cluster {
		return claim, "", errClaimsUnknown
	}
	has, err := parseMemGiQty(digStr(pvc, "status", "capacity", "storage"))
	if err != nil {
		has = asked // not bound yet
	}
	return volumeClaim{name, asked, has}, digStr(pvc, "metadata", "resourceVersion"), nil
}

// growClaims enlarges the claims to sizeGi, or with dryRun asks the cluster whether it would. One that fails does not
// keep the others small.
func (s *Service) growClaims(ctx context.Context, ns, cluster string, claims []volumeClaim, sizeGi int, dryRun bool) error {
	patch := s.api.MergePatchCore
	if dryRun {
		patch = s.api.DryRunMergePatchCore
	}
	var first error
	for _, c := range claims {
		if err := s.growClaim(ctx, ns, c.name, cluster, sizeGi, patch); err != nil && first == nil {
			first = err
		}
	}
	return first
}

// growClaim enlarges one instance's volume claim, never the other way: the patch carries the revision that was read, so
// of two API replicas with two sizes the second reads again, and the larger size stays.
func (s *Service) growClaim(ctx context.Context, ns, name, cluster string, sizeGi int, patch func(ctx context.Context, plural, ns, name string, patch map[string]any) error) error {
	for try := 1; ; try++ {
		claim, revision, err := s.instanceClaim(ctx, ns, name, cluster)
		if err != nil || claim.asked >= sizeGi {
			return err
		}
		err = patch(ctx, "persistentvolumeclaims", ns, name, map[string]any{
			"metadata": map[string]any{"resourceVersion": revision},
			"spec":     map[string]any{"resources": map[string]any{"requests": map[string]any{"storage": fmt.Sprintf("%dGi", sizeGi)}}},
		})
		var apiErr *kamajik8s.APIError
		if errors.As(err, &apiErr) && apiErr.Status == http.StatusConflict && try < 5 {
			continue
		}
		return err
	}
}

// growRefusal says why the cluster does not enlarge a volume. All of these are 403 there: a missing right of the
// provider's credential, a storage class that cannot expand (the PersistentVolumeClaimResize admission), a quota.
func growRefusal(err error) error {
	var apiErr *kamajik8s.APIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusForbidden {
		return err
	}
	switch {
	case strings.Contains(apiErr.Message, "must support resize"):
		return conflict("The disk of this database is full and cannot grow: its storage class does not allow it. Restore a backup into a new database with more storage, or ask your platform operator")
	case strings.Contains(apiErr.Message, " cannot "):
		return conflict("The portal has no permission to enlarge a full disk at this location yet. Ask your platform operator to update the access rules of the database cluster")
	}
	return conflict("The database cluster refused to enlarge the full disk. Ask your platform operator")
}
