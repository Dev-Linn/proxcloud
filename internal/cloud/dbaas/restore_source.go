package dbaas

import (
	"context"
	"reflect"
	"regexp"
	"strings"
)

// Both generations used four random bytes encoded as eight lowercase hex digits.
var restoreDatabaseID = regexp.MustCompile(`^(pc-d-|std-)[0-9a-f]{8}$`)
var postgresMajor = regexp.MustCompile(`^[1-9][0-9]+$`)

// CheckPostgresRestoreSource reads the source Application on the destination
// provider. It checks the desired backup wiring, not the availability of a
// base backup or WAL. The damaged database need not be healthy. This read
// does not lock the source or make the later create atomic with it.
func (s *Service) CheckPostgresRestoreSource(ctx context.Context, serviceID string, target DatabaseSpec, createdAt string) (bool, error) {
	if target.RestoreFrom == nil || target.Engine != EnginePostgreSQL || target.ProjectID == "" || !postgresMajor.MatchString(target.Version) ||
		serviceID == "" || serviceID != s.serviceID || !s.cfg.Backup.Enabled() {
		return false, nil
	}
	id := target.RestoreFrom.SourceID
	if !restoreDatabaseID.MatchString(id) || id == target.ID {
		return false, nil
	}
	app, err := s.api.GetApplication(ctx, s.cfg.ArgoNamespace, id)
	if err != nil {
		return false, err
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	meta, _ := app["metadata"].(map[string]any)
	rv := strings.TrimSpace(digStr(meta, "resourceVersion"))
	if app["kind"] != "Application" || app["apiVersion"] != "argoproj.io/v1alpha1" || !managedBy(app) ||
		meta["name"] != id || meta["namespace"] != s.cfg.ArgoNamespace || meta["deletionTimestamp"] != nil ||
		strings.TrimSpace(digStr(meta, "uid")) == "" || rv == "" || rv == "0" ||
		digStr(meta, "labels", LabelService) != serviceID || digStr(meta, "labels", LabelProject) != target.ProjectID {
		return false, nil
	}
	// The immediate create response predates the API server timestamp. Once
	// the sync has observed it, do not silently accept a recreated source.
	if createdAt != "" && meta["creationTimestamp"] != createdAt {
		return false, nil
	}
	// Matching S3 settings do not turn an operator-created source into a
	// platform-managed one. Retention and schedule changes are independent.
	if s.cfg.Backup.PlatformManaged && digStr(meta, "annotations", backupPolicyAnnotation) != platformBackupPolicy {
		return false, nil
	}
	project := s.cfg.ArgoProject
	if project == "" {
		project = "proxcloud-dbaas"
	}
	spec, _ := app["spec"].(map[string]any)
	source, _ := spec["source"].(map[string]any)
	helm, _ := source["helm"].(map[string]any)
	// Synced alone may describe the previous values while Argo catches up.
	compared, _ := dig(app, "status", "sync", "comparedTo").(map[string]any)
	phase := digStr(app, "status", "operationState", "phase")
	if digStr(app, "status", "sync", "status") != "Synced" || app["operation"] != nil || (phase != "" && phase != "Succeeded") ||
		!reflect.DeepEqual(compared["source"], source) || !reflect.DeepEqual(compared["destination"], spec["destination"]) {
		return false, nil
	}
	// The generated Application uses a single chart with inline values.
	// Do not infer the active store from an unapplied change or a set of
	// values overridden by another source or higher-priority Helm flags.
	// Even a lower-priority values file could fill in an omitted S3 prefix.
	if spec["sources"] != nil || spec["project"] != project ||
		digStr(spec, "destination", "namespace") != NamespaceFor(target.ProjectID) ||
		digStr(spec, "destination", "server") != "https://kubernetes.default.svc" ||
		source["chart"] != s.cfg.ChartName || source["repoURL"] != s.cfg.ChartRepo || strings.TrimSpace(digStr(source, "targetRevision")) == "" ||
		helm["parameters"] != nil || helm["fileParameters"] != nil || helm["valueFiles"] != nil || helm["values"] != nil {
		return false, nil
	}
	// Chart revisions can move independently. The PostgreSQL catalog key is
	// the major version. A physical restore is never a major upgrade.
	values, _ := helm["valuesObject"].(map[string]any)
	if values["engine"] != EnginePostgreSQL || values["engineVersion"] != target.Version ||
		digStr(values, "proxcloud", "projectId") != target.ProjectID || digStr(values, "proxcloud", "resourceId") != id ||
		dig(values, "backup", "enabled") != true {
		return false, nil
	}
	// Compare the provider's canonical source S3 block, including the SOURCE
	// Secret reference. The restore itself gets a NEW Secret. Retention and
	// the schedule (including on-demand only) are not part of store identity.
	want := backupValues(s.cfg, EnginePostgreSQL, id, target.ProjectID, BackupSpec{Enabled: true})
	return reflect.DeepEqual(dig(values, "backup", "s3"), want["s3"]), nil
}
