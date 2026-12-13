package dbaas

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"time"
)

// ErrBackupConflict is deliberately free of live object names and provider
// errors. A stale write must be reviewed again, not retried blindly.
var ErrBackupConflict = errors.New("database or backup settings changed; refresh before trying again")

// The creation marker prevents an implicit migration of an existing external
// store even if it happens to use the same bucket. It is not authorization.
const (
	backupPolicyAnnotation = "proxcloud.io/backup-policy"
	platformBackupPolicy   = "platform-postgresql-v1"
	backupUnavailable      = "unavailable"
)

// BackupPolicy is the client contract for this location, not authorization or
// a claim that a backup exists. Legacy locations have no policy field.
func (c Config) BackupPolicy() string {
	if !c.Backup.PlatformManaged {
		return ""
	}
	if c.Validate() != nil {
		return backupUnavailable
	}
	return platformBackupPolicy
}

// platformBackupBlock rechecks the database on the exact GET used for the
// write. The backup Secret already exists from CREATE. Schedule changes must
// not rotate it or point the application at a different backup location.
func (s *Service) platformBackupBlock(app map[string]any, projectID, dbID string) (map[string]any, error) {
	values, _ := dig(app, "spec", "source", "helm", "valuesObject").(map[string]any)
	block, _ := values["backup"].(map[string]any)
	project := s.cfg.ArgoProject
	if project == "" {
		project = "proxcloud-dbaas"
	}
	if !s.cfg.Backup.Enabled() || s.cfg.EgressFence || projectID == "" || dbID == "" ||
		digStr(app, "metadata", "annotations", backupPolicyAnnotation) != platformBackupPolicy || digStr(app, "spec", "project") != project ||
		digStr(app, "metadata", "labels", LabelProject) != projectID || digStr(app, "spec", "destination", "namespace") != NamespaceFor(projectID) ||
		digStr(app, "spec", "destination", "server") != "https://kubernetes.default.svc" || digStr(app, "spec", "source", "targetRevision") == "" ||
		digStr(app, "spec", "source", "chart") != s.cfg.ChartName || digStr(app, "spec", "source", "repoURL") != s.cfg.ChartRepo ||
		digStr(values, "proxcloud", "projectId") != projectID || digStr(values, "proxcloud", "resourceId") != dbID ||
		values["engine"] != EnginePostgreSQL || !slices.Contains(s.cfg.Engines[EnginePostgreSQL].Versions, digStr(values, "engineVersion")) || block["enabled"] != true {
		return nil, ErrBackupConflict
	}
	want := backupValues(s.cfg, EnginePostgreSQL, dbID, BackupSpec{Enabled: true})
	if _, err := PlatformRetentionDays(block["retentionDays"]); err != nil || !reflect.DeepEqual(block["s3"], want["s3"]) {
		return nil, ErrBackupConflict
	}
	if stamp, present := block["runAt"]; present {
		text, _ := stamp.(string)
		if _, err := time.Parse("20060102-150405", text); err != nil {
			return nil, ErrBackupConflict
		}
	}
	return block, nil
}

func (s *Service) setPlatformBackup(ctx context.Context, projectID, dbID string, spec BackupSpec) error {
	if err := ValidatePlatformSchedule(spec.Schedule); err != nil {
		return err
	}
	if spec.RetentionDays != 0 {
		if _, err := PlatformRetentionDays(spec.RetentionDays); err != nil {
			return err
		}
	}
	return s.PatchDatabaseApp(ctx, dbID, func(app map[string]any) error {
		block, err := s.platformBackupBlock(app, projectID, dbID)
		if err != nil {
			return err
		}
		days := spec.RetentionDays
		if days == 0 {
			days, err = PlatformRetentionDays(block["retentionDays"])
			if err != nil {
				return ErrBackupConflict
			}
		}
		// Only these keys belong to a schedule update. Keep runAt, restore,
		// destination, credentials reference and unrelated chart extensions.
		if spec.Schedule == "" {
			delete(block, "schedule")
		} else {
			block["schedule"] = spec.Schedule
		}
		block["retentionDays"] = days
		block["keepBackups"] = keepBackups(spec.Schedule, days)
		return nil
	})
}

// TriggerProjectBackup binds a manual run to the project that owns the
// request. An operator-configured provider retains its original semantics.
func (s *Service) TriggerProjectBackup(ctx context.Context, projectID, dbID, stamp string) error {
	if !s.cfg.Backup.PlatformManaged {
		return s.TriggerBackup(ctx, dbID, stamp)
	}
	if _, err := time.Parse("20060102-150405", stamp); err != nil {
		return ErrBackupConflict
	}
	return s.PatchDatabaseApp(ctx, dbID, func(app map[string]any) error {
		block, err := s.platformBackupBlock(app, projectID, dbID)
		if err != nil {
			return err
		}
		if digStr(block, "runAt") >= stamp {
			return ErrBackupConflict
		}
		block["runAt"] = stamp
		return nil
	})
}
