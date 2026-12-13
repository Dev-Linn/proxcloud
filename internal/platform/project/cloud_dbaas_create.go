package project

// cloud_dbaas_create.go — the create-time pieces of Managed Databases. On Proxmox the DB cluster
// exposes a database through a MetalLB-assigned address in a routable services subnet that
// tenants reach over their normal egress, and isolation is loadBalancerSourceRanges — so create
// has no tenant-network leg: nothing is resolved, shared or placed before the Application is
// applied.

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/mutex-solutions/proxcloud/internal/cloud"
	"github.com/mutex-solutions/proxcloud/internal/cloud/dbaas"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
)

// The external ID on the wire has no service qualifier. Do not resolve a
// collision by list order, even if only one of the rows has backups enabled.
func postgresRestoreRow(rows []cloud.CloudResource, serviceID, region string, spec dbaas.DatabaseSpec) *cloud.CloudResource {
	var source *cloud.CloudResource
	for i := range rows {
		if rows[i].ExternalID != spec.RestoreFrom.SourceID {
			continue
		}
		if source != nil {
			return nil
		}
		source = &rows[i]
	}
	if source == nil || source.ID == "" || source.Type != cloud.TypeDatabaseCluster || source.ProjectID != spec.ProjectID ||
		source.ServiceID != serviceID || source.Region != region || source.ExternalID == spec.ID {
		return nil
	}
	d, _ := source.Data["database"].(map[string]any)
	backup, _ := d["backup"].(map[string]any)
	if created, present := d["created_at"]; present {
		if _, ok := created.(string); !ok {
			return nil
		}
	}
	if d["id"] != source.ExternalID || d["engine"] != dbaas.EnginePostgreSQL || d["version"] != spec.Version || backup["enabled"] != true {
		return nil
	}
	return source
}

func postgresRestoreLocation(r *http.Request, proj *Project, es *externalservice.ExternalService, region, configured string) bool {
	if !es.IsDbaas() || es.IsDisabled() || es.ID == "" || strings.TrimSpace(region) == "" ||
		!es.ServiceEnabledInRegion("database", region) || (configured != "" && configured != region) {
		return false
	}
	bindings := 0
	for _, binding := range proj.Services {
		if svcField(binding, "serviceId") == es.ID {
			bindings++
		}
	}
	if provider := proj.ServiceProvider(es.ID); bindings != 1 || (provider != "" && provider != "dbaas") {
		return false
	}
	for _, requested := range r.Header.Values("x-region-id") {
		if requested != region {
			return false
		}
	}
	return true
}

func (h *Handler) checkPostgresRestore(r *http.Request, proj *Project, es *externalservice.ExternalService, ds *dbaas.Service, region string, spec dbaas.DatabaseSpec) error {
	if proj.ID != spec.ProjectID || !postgresRestoreLocation(r, proj, es, region, ds.Config().Region) {
		return httpx.BadRequest("restore: select the source database's service and region")
	}
	rows, err := h.cloud.FindByProjectAndType(r.Context(), proj.ID, cloud.TypeDatabaseCluster)
	if err != nil {
		return httpx.NewError(http.StatusServiceUnavailable, http.StatusServiceUnavailable, "restore: could not read the database list")
	}
	source := postgresRestoreRow(rows, es.ID, region, spec)
	if source == nil {
		return httpx.BadRequest("restore: select one PostgreSQL source with backups in this location and the same major version")
	}
	db := source.Data["database"].(map[string]any)
	created, _ := db["created_at"].(string)
	ok, err := ds.CheckPostgresRestoreSource(r.Context(), es.ID, spec, created)
	if err != nil {
		return httpx.NewError(http.StatusServiceUnavailable, http.StatusServiceUnavailable, "restore: could not read the source database")
	}
	if !ok {
		return httpx.NewError(http.StatusConflict, http.StatusConflict, "restore: source database or backup settings changed; refresh and review the source")
	}
	return nil
}

// dbaasSourceForRestore proves the restore source belongs to THIS project and matches the
// engine being created. Cross-project recovery would be a data breach with a friendly UI, and
// a cross-engine one is a corrupt datadir.
func (h *Handler) dbaasSourceForRestore(ctx context.Context, proj *Project, spec dbaas.DatabaseSpec) (*cloud.CloudResource, error) {
	rows, err := h.cloud.FindByProjectAndType(ctx, proj.ID, cloud.TypeDatabaseCluster)
	if err != nil {
		return nil, fmt.Errorf("could not verify the source database")
	}
	for i := range rows {
		cr := &rows[i]
		if cr.ExternalID != spec.RestoreFrom.SourceID {
			continue
		}
		d, _ := cr.Data["database"].(map[string]any)
		if engine, _ := d["engine"].(string); engine != spec.Engine {
			return nil, fmt.Errorf("the source database runs %s, not %s", engine, spec.Engine)
		}
		if backup, _ := d["backup"].(map[string]any); backup == nil || backup["enabled"] != true {
			return nil, fmt.Errorf("the source database has no backups to restore from")
		}
		return cr, nil
	}
	return nil, fmt.Errorf("source database %q is not in this project", spec.RestoreFrom.SourceID)
}
