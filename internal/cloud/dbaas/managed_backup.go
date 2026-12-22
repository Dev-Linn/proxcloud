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
var ErrBackupOff = errors.New("backups are not turned on for this database; turn them on first (SET_BACKUP with enabled: true), which can restart its instances")

// errBackupUnwired stops a first patch before any write: the namespace and the
// credentials come first, then the patch runs again on a fresh read.
var errBackupUnwired = errors.New("dbaas: database is not wired to the backup store yet")

// The marker, set at creation or when the owner turns backups on, prevents an
// implicit migration of an existing external store even if it happens to use
// the same bucket. It is not authorization.
const (
	backupPolicyAnnotation = "proxcloud.io/backup-policy"
	platformBackupPolicy   = "platform-db-v1"
	// legacyPlatformBackupPolicy is the marker PostgreSQL databases were wired with while the platform store
	// took no other engine. It stays on their Applications and means the same policy.
	legacyPlatformBackupPolicy = "platform-postgresql-v1"
	backupUnavailable          = "unavailable"
)

// platformBackupMarked reports whether the Application was wired to the platform-managed store, at creation or later.
func platformBackupMarked(app map[string]any, engine string) bool {
	marker := digStr(app, "metadata", "annotations", backupPolicyAnnotation)
	return Capabilities[engine]["BACKUP"] &&
		(marker == platformBackupPolicy || marker == legacyPlatformBackupPolicy && engine == EnginePostgreSQL)
}

// BackupPolicy is the client contract for this location, not authorization or
// a claim that a backup exists. Legacy locations have no policy field.
func (c Config) BackupPolicy() string {
	if !c.Backup.PlatformManaged {
		return ""
	}
	if c.Validate() != nil {
		return backupUnavailable
	}
	for engine, offer := range c.Engines {
		if len(offer.Versions) > 0 && c.BacksUp(engine) {
			return platformBackupPolicy
		}
	}
	return backupUnavailable
}

// platformBackupTarget returns the values of the project's own database at
// this location if the store takes its engine, nil for any other Application.
func (s *Service) platformBackupTarget(app map[string]any, projectID, dbID string) map[string]any {
	values, _ := dig(app, "spec", "source", "helm", "valuesObject").(map[string]any)
	engine := digStr(values, "engine")
	project := s.cfg.ArgoProject
	if project == "" {
		project = "proxcloud-dbaas"
	}
	if !s.cfg.BacksUp(engine) || projectID == "" || dbID == "" || digStr(app, "spec", "project") != project ||
		digStr(app, "metadata", "labels", LabelProject) != projectID || digStr(app, "spec", "destination", "namespace") != NamespaceFor(projectID) ||
		digStr(app, "spec", "destination", "server") != "https://kubernetes.default.svc" || digStr(app, "spec", "source", "targetRevision") == "" ||
		digStr(app, "spec", "source", "chart") != s.cfg.ChartName || digStr(app, "spec", "source", "repoURL") != s.cfg.ChartRepo ||
		digStr(values, "proxcloud", "projectId") != projectID || digStr(values, "proxcloud", "resourceId") != dbID ||
		(!slices.Contains(s.cfg.Engines[engine].Versions, digStr(values, "engineVersion")) && !VersionRetired(engine, digStr(values, "engineVersion"))) {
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
	values := s.platformBackupTarget(app, projectID, dbID)
	block, _ := values["backup"].(map[string]any)
	engine := digStr(values, "engine")
	if !platformBackupMarked(app, engine) || block["enabled"] != true {
		return nil, ErrBackupConflict
	}
	want := backupValues(s.cfg, engine, dbID, projectID, BackupSpec{Enabled: true})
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
				on.RetentionDays = s.cfg.Backup.defaultRetentionDays()
			}
			meta := app["metadata"].(map[string]any)
			annotations, _ := meta["annotations"].(map[string]any)
			if annotations == nil {
				annotations = map[string]any{}
				meta["annotations"] = annotations
			}
			annotations[backupPolicyAnnotation] = platformBackupPolicy
			values := dig(app, "spec", "source", "helm", "valuesObject").(map[string]any)
			engine := digStr(values, "engine")
			values["backup"] = backupValues(s.cfg, engine, dbID, projectID, on)
			// The sidecar restarts these two anyway, so they take the provider's chart if it is newer: an older one starts
			// the first backup before that restart, and it fails. The other engines keep their pin: a newer chart can restart them.
			src := dig(app, "spec", "source").(map[string]any)
			if pin := digStr(src, "targetRevision"); (engine == EnginePostgreSQL || engine == EngineFerretDB) && ValidateUpgradePath(pin, s.cfg.ChartVersion) == nil {
				src["targetRevision"] = s.cfg.ChartVersion
			}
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
		delete(block, "schedule")
		delete(block, "incrementalSchedule") // mysql only, derived from the schedule
		if spec.Schedule != "" {
			block["schedule"] = spec.Schedule
			engine := digStr(app, "spec", "source", "helm", "valuesObject", "engine")
			if incr := IncrementalSchedule(engine, spec.Schedule); incr != "" {
				block["incrementalSchedule"] = incr
			}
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
