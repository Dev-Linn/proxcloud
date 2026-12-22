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

// ErrBackupOff answers a backup request for a database made before its location
// had the platform store: only its owner turns backups on, with SET_BACKUP.
var ErrBackupOff = errors.New("backups are not turned on for this database; turn them on first (SET_BACKUP with enabled: true), which restarts its instances")

// errBackupUnwired stops a first patch before any write: the namespace and the
// credentials come first, then the patch runs again on a fresh read.
var errBackupUnwired = errors.New("dbaas: database is not wired to the backup store yet")

// The marker, set at creation or when the owner turns backups on, prevents an
// implicit migration of an existing external store even if it happens to use
// the same bucket. It is not authorization.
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
	if c.Validate() != nil || len(c.Engines[EnginePostgreSQL].Versions) == 0 {
		return backupUnavailable
	}
	return platformBackupPolicy
}

// platformBackupTarget returns the values of the project's own PostgreSQL
// database at this location, nil for any other Application.
func (s *Service) platformBackupTarget(app map[string]any, projectID, dbID string) map[string]any {
	values, _ := dig(app, "spec", "source", "helm", "valuesObject").(map[string]any)
	project := s.cfg.ArgoProject
	if project == "" {
		project = "proxcloud-dbaas"
	}
	if !s.cfg.Backup.Enabled() || projectID == "" || dbID == "" || digStr(app, "spec", "project") != project ||
		digStr(app, "metadata", "labels", LabelProject) != projectID || digStr(app, "spec", "destination", "namespace") != NamespaceFor(projectID) ||
		digStr(app, "spec", "destination", "server") != "https://kubernetes.default.svc" || digStr(app, "spec", "source", "targetRevision") == "" ||
		digStr(app, "spec", "source", "chart") != s.cfg.ChartName || digStr(app, "spec", "source", "repoURL") != s.cfg.ChartRepo ||
		digStr(values, "proxcloud", "projectId") != projectID || digStr(values, "proxcloud", "resourceId") != dbID ||
		values["engine"] != EnginePostgreSQL || !slices.Contains(s.cfg.Engines[EnginePostgreSQL].Versions, digStr(values, "engineVersion")) {
		return nil
	}
	return values
}

// platformBackupOff reports a database made before its location had the platform
// store: no marker and no backup block at all. A database with either belongs to
// a store already, and is never moved from it.
func (s *Service) platformBackupOff(app map[string]any, projectID, dbID string) bool {
	values := s.platformBackupTarget(app, projectID, dbID)
	annotations, _ := dig(app, "metadata", "annotations").(map[string]any)
	_, marked := annotations[backupPolicyAnnotation]
	_, wired := values["backup"]
	return values != nil && !marked && !wired
}

// platformBackupBlock rechecks the database on the exact GET used for the
// write. The backup Secret already exists from CREATE or from turning backups
// on. Schedule changes must not rotate it or point the application at a
// different backup location.
func (s *Service) platformBackupBlock(app map[string]any, projectID, dbID string) (map[string]any, error) {
	block, _ := s.platformBackupTarget(app, projectID, dbID)["backup"].(map[string]any)
	if digStr(app, "metadata", "annotations", backupPolicyAnnotation) != platformBackupPolicy || block["enabled"] != true {
		return nil, ErrBackupConflict
	}
	want := backupValues(s.cfg, EnginePostgreSQL, dbID, projectID, BackupSpec{Enabled: true})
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
	prepared := false
	patch := func(app map[string]any) error {
		if s.platformBackupOff(app, projectID, dbID) {
			switch {
			case !spec.Enabled:
				return ErrBackupOff
			case !prepared:
				return errBackupUnwired
			}
			// What CREATE writes, in one patch: the marker and the block.
			on := spec
			if on.RetentionDays == 0 {
				on.RetentionDays = s.cfg.Backup.defaultRetentionDays(EnginePostgreSQL)
			}
			meta := app["metadata"].(map[string]any)
			annotations, _ := meta["annotations"].(map[string]any)
			if annotations == nil {
				annotations = map[string]any{}
				meta["annotations"] = annotations
			}
			annotations[backupPolicyAnnotation] = platformBackupPolicy
			dig(app, "spec", "source", "helm", "valuesObject").(map[string]any)["backup"] = backupValues(s.cfg, EnginePostgreSQL, dbID, projectID, on)
			return nil
		}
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
	}
	err := s.PatchDatabaseApp(ctx, dbID, patch)
	if !errors.Is(err, errBackupUnwired) {
		return err
	}
	// The egress fence of an older namespace does not admit the store, and the
	// Secret must exist before the instances roll. Both are applied, so a retry
	// after a failure here or at the patch below repeats them unharmed.
	if err := s.EnsureProjectNamespace(ctx, projectID); err != nil {
		return err
	}
	if err := s.applyBackupSecret(ctx, projectID, dbID); err != nil {
		return err
	}
	prepared = true
	return s.PatchDatabaseApp(ctx, dbID, patch)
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
		if s.platformBackupOff(app, projectID, dbID) {
			return ErrBackupOff
		}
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
