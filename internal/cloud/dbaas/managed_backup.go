package dbaas

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"path"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/mutex-solutions/proxcloud/pkg/httpx"
)

// ErrBackupConflict is deliberately free of live object names and provider
// errors. A stale write must be reviewed again, not retried blindly.
var ErrBackupConflict = conflict("database or backup settings changed; refresh before trying again")

// ErrBackupOff answers a backup request for a database made before its location
// had the platform store: only its owner turns backups on, with SET_BACKUP.
var ErrBackupOff = conflict("backups are not turned on for this database; turn them on first (SET_BACKUP with enabled: true), which can restart its instances")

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
	engine, version := digStr(values, "engine"), digStr(values, "engineVersion")
	offered := s.cfg.Engines[engine].Versions
	project := s.cfg.ArgoProject
	if project == "" {
		project = "proxcloud-dbaas"
	}
	if !s.cfg.BacksUp(engine) || projectID == "" || dbID == "" || digStr(app, "spec", "project") != project ||
		digStr(app, "metadata", "labels", LabelProject) != projectID || digStr(app, "spec", "destination", "namespace") != NamespaceFor(projectID) ||
		digStr(app, "spec", "destination", "server") != "https://kubernetes.default.svc" || digStr(app, "spec", "source", "targetRevision") == "" ||
		digStr(app, "spec", "source", "chart") != s.cfg.ChartName || digStr(app, "spec", "source", "repoURL") != s.cfg.ChartRepo ||
		digStr(values, "proxcloud", "projectId") != projectID || digStr(values, "proxcloud", "resourceId") != dbID ||
		(!slices.Contains(offered, version) && !slices.Contains(KeptVersions(engine, offered), version)) {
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

// The limits of a MariaDB database on the platform store: every backup is a full copy, in the store that also takes the
// log archive of every PostgreSQL database, and a full store stops that archive.
const (
	mariaDBMaxRetentionDays = 7
	mariaDBBackupsADay      = 3 // of any kind; with three there, none is started by hand
)

// onceADay matches a schedule with one fixed minute and one fixed hour.
var onceADay = regexp.MustCompile(`^[0-9]+ [0-9]+ `)

// mariaDBRefusal answers a backup request with a sentence the console shows as it is (reason mariadb_backup).
func mariaDBRefusal(status int, msg string) error {
	return httpx.NewError(status, status, msg).WithDetails(map[string]any{"reason": "mariadb_backup"})
}

// ErrMariaDBRetention refuses a retention a MariaDB database cannot have on the platform store.
var ErrMariaDBRetention = mariaDBRefusal(http.StatusBadRequest, "backup: every backup of a MariaDB database is a full copy: "+LimitText("retentionDays", 1, mariaDBMaxRetentionDays))

// mariaDBBackupLimits checks a change of the backups on the platform store. has is the schedule the database has: it is
// taken again whatever it is, so that a database from before the limit can come down to fewer days, and so that a change
// the cluster refused can be taken back.
func mariaDBBackupLimits(has, schedule string, days int) error {
	if schedule != "" && schedule != has && !onceADay.MatchString(schedule) {
		return mariaDBRefusal(http.StatusBadRequest, "backup: every backup of a MariaDB database is a full copy, so the schedule names one minute and one hour, such as \"0 2 * * *\", and runs once a day at most")
	}
	if days > mariaDBMaxRetentionDays {
		return ErrMariaDBRetention
	}
	return nil
}

// mariaDBBackupTimes are when the backups in the store began, oldest first. The names are mariadb-operator's
// (physicalbackup-20261224020000.xb.gz, UTC), the folder is the chart's (templates/mariadb/backup.yaml).
func (s *Service) mariaDBBackupTimes(ctx context.Context, projectID, dbID string) ([]time.Time, error) {
	if s.cfg.BackupFiles == nil {
		return nil, errors.New("dbaas: the platform backup store cannot be listed")
	}
	names, err := s.cfg.BackupFiles(ctx, projectID, "proxcloud/"+dbID+"/")
	if err != nil {
		return nil, err
	}
	var out []time.Time
	for _, name := range names {
		stamp, isBackup := strings.CutPrefix(path.Base(name), "physicalbackup-")
		stamp, _, _ = strings.Cut(stamp, ".")
		if at, err := time.Parse("20060102150405", stamp); isBackup && err == nil {
			out = append(out, at)
		}
	}
	slices.SortFunc(out, time.Time.Compare)
	return out, nil
}

// mariaDBRunAllowed refuses a backup by hand while the store has mariaDBBackupsADay that began in the last 24 hours, and
// while the one asked for last (runAt) has no file yet: a file is there only once its run is over, and a second request
// would take the place of the first. After an hour without a file that run counts as failed. Both times in the answers
// are the first at which the same request can pass, to the full minute.
// ponytail: a run that takes longer than an hour can leave one file more in a day; the run's own state would close that.
func (s *Service) mariaDBRunAllowed(ctx context.Context, projectID, dbID, runAt string, now time.Time) error {
	times, err := s.mariaDBBackupTimes(ctx, projectID, dbID)
	if err != nil {
		slog.WarnContext(ctx, "dbaas: the backup store was not listed, so no backup was started", "database", dbID, "error", err)
		return mariaDBRefusal(http.StatusServiceUnavailable, "The backup store does not answer, so no backup was started. Try again in a few minutes")
	}
	times = slices.DeleteFunc(times, func(t time.Time) bool { return now.Sub(t) >= 24*time.Hour })
	from := func(t time.Time) string { return t.Add(time.Minute - time.Second).Format("2006-01-02 15:04") }
	if n := len(times); n >= mariaDBBackupsADay {
		return mariaDBRefusal(http.StatusConflict, fmt.Sprintf("This database has %d backups of the last 24 hours, and each is a full copy. Try again from %s UTC on",
			n, from(times[n-mariaDBBackupsADay].Add(24*time.Hour))))
	}
	if last, err := time.Parse("20060102-150405", runAt); err == nil && now.Sub(last) < time.Hour &&
		!slices.ContainsFunc(times, func(t time.Time) bool { return !t.Before(last) }) {
		return mariaDBRefusal(http.StatusConflict, fmt.Sprintf("The backup asked for at %s UTC is not completed. Try again when it is, or from %s UTC on if it failed",
			last.Format("15:04"), from(last.Add(time.Hour))))
	}
	return nil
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
		engine := digStr(app, "spec", "source", "helm", "valuesObject", "engine")
		if s.platformBackupOff(app, projectID, dbID) {
			on := spec
			if on.RetentionDays == 0 {
				on.RetentionDays = s.cfg.Backup.defaultRetentionDays(engine)
			}
			if !spec.Enabled {
				return ErrBackupOff
			}
			if engine == EngineMariaDB {
				if err := mariaDBBackupLimits("", on.Schedule, on.RetentionDays); err != nil {
					return err
				}
			}
			// What CREATE writes, in one patch: the marker and the block.
			meta := app["metadata"].(map[string]any)
			annotations, _ := meta["annotations"].(map[string]any)
			if annotations == nil {
				annotations = map[string]any{}
				meta["annotations"] = annotations
			}
			annotations[backupPolicyAnnotation] = platformBackupPolicy
			values, held := appValues(app), holdForImage(app, false)
			values["backup"] = backupValues(s.cfg, engine, dbID, projectID, on)
			s.cfg.setStaging(values)
			// The sidecar restarts these two anyway, so they take the provider's chart if it is newer: an older one starts
			// the first backup before that restart, and it fails. The other engines keep their pin: a newer chart can restart them.
			// So do several instances on a chart before postgresImagesChart: the newer one changes the image, and it now comes
			// with the limit of the log, which CloudNativePG refuses together.
			src := dig(app, "spec", "source").(map[string]any)
			if pin := digStr(src, "targetRevision"); (chartAtLeast(pin, postgresImagesChart) || intAt(values, "instances") < 2) && (engine == EnginePostgreSQL || engine == EngineFerretDB) && ValidateUpgradePath(pin, s.cfg.ChartVersion) == nil {
				src["targetRevision"] = s.cfg.ChartVersion
			}
			if err := held(); err != nil {
				return err
			}
			if !prepared { // nothing is written before every refusal was asked
				return errBackupUnwired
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
		if engine == EngineMariaDB {
			has, err := s.mariaDBSchedule(ctx, app)
			if err != nil {
				return err
			}
			if err := mariaDBBackupLimits(has, spec.Schedule, days); err != nil {
				return err
			}
			if err := s.mariaDBBackupHeld(ctx, app, spec.Schedule, s.providerStore(projectID)); err != nil {
				return err
			}
		}
		// Only these keys belong to a schedule update. Keep runAt, restore,
		// destination, credentials reference and unrelated chart extensions.
		delete(block, "schedule")
		delete(block, "incrementalSchedule") // mysql only, derived from the schedule
		if spec.Schedule != "" {
			block["schedule"] = spec.Schedule
			if incr := IncrementalSchedule(engine, spec.Schedule); incr != "" {
				block["incrementalSchedule"] = incr
			}
		}
		block["retentionDays"] = days
		block["keepBackups"] = keepBackups(spec.Schedule, days)
		s.cfg.setStaging(appValues(app))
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
	now, err := time.Parse("20060102-150405", stamp)
	if err != nil {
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
		if values := appValues(app); digStr(values, "engine") == EngineMariaDB {
			if err := s.mariaDBRunAllowed(ctx, projectID, dbID, digStr(block, "runAt"), now); err != nil {
				return err
			}
			s.cfg.setStaging(values)
		}
		block["runAt"] = stamp
		return nil
	})
}
