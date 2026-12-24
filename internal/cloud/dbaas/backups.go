package dbaas

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/cloud/client"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
)

// backups.go: the backups of a MariaDB database as the store has them. mariadb-operator keeps one PhysicalBackup object
// for a schedule and none for a run, so the object says nothing about what can be restored; the files do. Its restore
// takes the newest file that is not younger than the time it is given, and waits for ever when there is none.

// mariaDBFile is a file mariadb-operator writes and reads back; the second its run started is in the name.
var mariaDBFile = regexp.MustCompile(`^physicalbackup-(\d{14})\.xb(\.(gz|bz2|zst))?$`)

const mariaDBRunTime = "20060102150405"

// storeWait bounds the listing of one folder. A page and a create wait for it. A variable for the tests only.
var storeWait = 10 * time.Second

// errStoreAway says that the store did not answer, which is never "no backups".
var errStoreAway = errors.New("dbaas: the backup store did not answer")

// errStoreRefused is an errStoreAway of one database: the store answered, and does not take its keys or its bucket.
var errStoreRefused = fmt.Errorf("%w for this database", errStoreAway)

// storedBackup is one backup file: when its run started, when the file was complete, and its size.
type storedBackup struct {
	name     string
	at, done time.Time
	size     int64
}

func mariaDBFileTime(name string) (time.Time, bool) {
	m := mariaDBFile.FindStringSubmatch(name)
	if m == nil {
		return time.Time{}, false
	}
	at, err := time.Parse(mariaDBRunTime, m[1])
	return at, err == nil
}

// mariaDBBackupFolder is where a MariaDB database's files are, the twin of the chart's
// database-cluster.mariadbBackupStorage (prefix).
func mariaDBBackupFolder(cfg Config, projectID, dbID string) string {
	return cmp.Or(cfg.Backup.PrefixFor(projectID), "proxcloud") + "/" + dbID + "/"
}

// sameStore reports that two s3 blocks of a database's values are one place. How it is addressed is not part of that: the
// operator is not told, and no file moves for it. Nor is the Secret, whose name follows from the database.
func sameStore(a, b map[string]any) bool {
	for _, k := range []string{"endpoint", "bucket", "prefix", "region", "caCertSecret"} {
		if digStr(a, k) != digStr(b, k) {
			return false
		}
	}
	return true
}

// providerStore is the s3 block of a database that is wired to the provider's store as it is configured now.
func (s *Service) providerStore(projectID string) map[string]any {
	return backupValues(s.cfg, EngineMariaDB, "", projectID, BackupSpec{Enabled: true})["s3"].(map[string]any)
}

// wiredStore is the s3 block of the store a database's backups are in: the one in its values. A chart that keeps one
// backup object for good never got past another store (mariaDBBackupHeld), so there it is the one of the last sync that
// succeeded.
func wiredStore(app map[string]any) map[string]any {
	if !chartAtLeast(digStr(app, "spec", "source", "targetRevision"), mariaDBBackupChart) {
		if s3, ok := dig(lastApplied(app), "helm", "valuesObject", "backup", "s3").(map[string]any); ok {
			return s3
		}
	}
	s3, _ := dig(appValues(app), "backup", "s3").(map[string]any)
	return s3
}

// mariaDBFiles lists the backups of one database in the store that s3 names, newest first. The platform's own store is
// asked at its admin address with its root key, as for a project's backup user; an operator's at its endpoint with its
// keys. A provider that was moved to another store since says nothing about a database that was not: that one is asked for
// with the keys the database itself has. A private CA is in the Secret that the database reads it from.
func (s *Service) mariaDBFiles(ctx context.Context, projectID, dbID string, s3 map[string]any) ([]storedBackup, error) {
	b, ns := s.cfg.Backup, NamespaceFor(projectID)
	store := client.ObjectStoreConfig{S3Endpoint: b.Endpoint, Region: b.Region, ProjectAccessKey: b.AccessKey, ProjectSecretKey: b.SecretKey, CABundle: b.CACert}
	pathStyle, bucket, folder := b.PathStyle, b.BucketFor(projectID), mariaDBBackupFolder(s.cfg, projectID, dbID)
	caSecret := b.CACertSecret
	if s3 != nil && !sameStore(s3, s.providerStore(projectID)) {
		keys, err := s.api.GetSecretData(ctx, ns, digStr(s3, "credsSecret"))
		if err != nil {
			return nil, err
		}
		store = client.ObjectStoreConfig{S3Endpoint: digStr(s3, "endpoint"), Region: digStr(s3, "region"),
			ProjectAccessKey: string(keys[BackupCredKeys.AWSAccess]), ProjectSecretKey: string(keys[BackupCredKeys.AWSSecret])}
		pathStyle, bucket, folder = dig(s3, "pathStyle") != false, digStr(s3, "bucket"), cmp.Or(digStr(s3, "prefix"), "proxcloud")+"/"+dbID+"/"
		caSecret = digStr(s3, "caCertSecret")
	} else if b.PlatformManaged {
		store.S3Endpoint, store.ProjectAccessKey, store.ProjectSecretKey, pathStyle = b.AdminEndpoint, b.AdminAccessKey, b.AdminSecretKey, true
		caSecret = ""
	}
	if caSecret != "" && store.CABundle == "" {
		data, err := s.api.GetSecretData(ctx, ns, caSecret)
		if err != nil {
			return nil, err
		}
		store.CABundle = string(data["ca.crt"])
	}
	wait, cancel := context.WithTimeout(ctx, storeWait)
	defer cancel()
	objects, err := client.ListFolder(wait, store, pathStyle, bucket, folder)
	if err != nil {
		slog.WarnContext(ctx, "dbaas: the backups of a database could not be listed", "database", dbID, "error", err)
		if errors.Is(err, client.ErrStoreRefused) {
			return nil, errStoreRefused
		}
		return nil, errStoreAway
	}
	out := []storedBackup{}
	for _, o := range objects {
		name := strings.TrimPrefix(o.Key, folder)
		if at, ok := mariaDBFileTime(name); ok {
			out = append(out, storedBackup{name: name, at: at, done: o.Modified, size: o.Size})
		}
	}
	slices.SortFunc(out, func(a, b storedBackup) int { return b.at.Compare(a.at) })
	return out, nil
}

// backupRun is the last run of a MariaDB database: the phase is pending, running or failed, and "" for one that is over
// and left its file.
type backupRun struct {
	name, phase, message string
	at                   time.Time
}

// mariaDBBackups is the last run and the files. The run is read first: one that ends in between has its file then.
func (s *Service) mariaDBBackups(ctx context.Context, projectID, dbID string, s3 map[string]any) (*backupRun, []storedBackup, error) {
	run, err := s.mariaDBLastRun(ctx, projectID, dbID, time.Now())
	if err != nil {
		return nil, nil, err
	}
	files, err := s.mariaDBFiles(ctx, projectID, dbID, s3)
	if err != nil {
		return nil, nil, err
	}
	if run != nil && slices.ContainsFunc(files, func(f storedBackup) bool { return f.at.Equal(run.at) }) {
		run.phase, run.message = "", ""
	}
	return run, files, nil
}

// mariaDBLastRun reads the newest status.lastScheduleTime of the database's PhysicalBackups and what became of that
// run's pod, nil when nothing ran yet. The operator's own "Failed" is not used: it stays while one of the last five
// failed jobs is kept, also after good runs. The portal may not read jobs, so between two attempts of a run, when there
// is no pod that lives, the run shows as failed.
func (s *Service) mariaDBLastRun(ctx context.Context, projectID, dbID string, now time.Time) (*backupRun, error) {
	ns := NamespaceFor(projectID)
	plural, group, version := BackupCRFor(EngineMariaDB)
	objects, err := s.api.ListCRs(ctx, group, version, plural, ns, "")
	if err != nil {
		return nil, err
	}
	var run *backupRun
	for _, o := range objects {
		at, err := time.Parse(time.RFC3339, digStr(o, "status", "lastScheduleTime"))
		if err != nil || digStr(o, "spec", "mariaDbRef", "name") != dbID || (run != nil && !at.After(run.at)) {
			continue
		}
		run = &backupRun{name: digStr(o, "metadata", "name") + "-" + at.UTC().Format(mariaDBRunTime), at: at.UTC()}
	}
	if run == nil {
		return nil, nil
	}
	pods, err := s.api.ListPods(ctx, ns, "job-name="+run.name)
	if err != nil {
		return nil, err
	}
	for _, pod := range pods {
		switch digStr(pod, "status", "phase") {
		case "Pending", "Running": // the copy itself is an init container: the pod is Pending while it runs
			run.phase, run.message = "running", ""
			if digStr(pod, "spec", "nodeName") == "" {
				run.phase, run.message = "pending", unschedulable(pods, run.name)
			}
			return run, nil
		}
		run.message = cmp.Or(podFailure(pod), run.message)
	}
	run.phase = "failed"
	// The operator writes the time before it makes the job, and the job makes the pod.
	if len(pods) == 0 && now.Sub(run.at) < time.Minute {
		run.phase = "running"
	}
	return run, nil
}

// podFailure is why a pod failed, in the words of the kubelet: an eviction, or the container that ended badly.
func podFailure(pod map[string]any) string {
	if msg := digStr(pod, "status", "message"); msg != "" {
		return msg
	}
	for _, list := range []string{"initContainerStatuses", "containerStatuses"} {
		items, _ := dig(pod, "status", list).([]any)
		for _, item := range items {
			c, _ := item.(map[string]any)
			end, _ := dig(c, "state", "terminated").(map[string]any)
			if code, _ := end["exitCode"].(float64); code != 0 {
				return fmt.Sprintf("%s ended with exit code %.0f (%s)", digStr(c, "name"), code, cmp.Or(digStr(end, "message"), digStr(end, "reason"), "no reason given"))
			}
		}
	}
	return ""
}

// listMariaDBBackups is ListBackups for MariaDB: the files that can be restored, below the last run while that left none.
func (s *Service) listMariaDBBackups(ctx context.Context, projectID, dbID string) ([]map[string]any, error) {
	app, err := s.api.GetApplication(ctx, s.cfg.ArgoNamespace, dbID)
	if err != nil {
		return nil, err
	}
	run, files, err := s.mariaDBBackups(ctx, projectID, dbID, wiredStore(app))
	if errors.Is(err, errStoreAway) {
		return nil, httpx.NewError(http.StatusServiceUnavailable, http.StatusServiceUnavailable,
			"The backup store does not answer, so the backups of this database cannot be listed. Try again in a moment")
	}
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, len(files)+1)
	if run != nil && run.phase != "" {
		at := run.at.Format(time.RFC3339)
		out = append(out, map[string]any{"name": run.name, "phase": run.phase, "createdAt": at, "startedAt": at, "finishedAt": "", "error": run.message})
	}
	for _, f := range files {
		at := f.at.Format(time.RFC3339)
		out = append(out, map[string]any{"name": f.name, "phase": "completed", "createdAt": at, "startedAt": at,
			"finishedAt": f.done.UTC().Format(time.RFC3339), "sizeBytes": f.size, "error": ""})
	}
	return out, nil
}

// lastMariaDBBackup is `last_backup` of a MariaDB database's row: how the last run went (completed, running, pending,
// failed, none, or unknown while the store does not answer) and when the newest file's run started.
func (s *Service) lastMariaDBBackup(ctx context.Context, projectID, dbID string, s3 map[string]any) (map[string]any, error) {
	run, files, err := s.mariaDBBackups(ctx, projectID, dbID, s3)
	if err != nil {
		return map[string]any{"phase": "unknown"}, err
	}
	out := map[string]any{"phase": "none"}
	if len(files) > 0 {
		out["phase"], out["completed_at"] = "completed", files[0].at.Format(time.RFC3339)
	}
	if run != nil && run.phase != "" {
		out["phase"], out["started_at"] = run.phase, run.at.Format(time.RFC3339)
		if run.message != "" {
			out["error"] = run.message
		}
	}
	return out, nil
}

// storeAwaySince is, for each provider and store, when the sync last found that store away. A page of databases waits for
// the sync, so a store the portal cannot reach costs syncStoreWait once in storeAwayFor, not on every page and for every
// database.
var storeAwaySince sync.Map // service id and endpoint -> time.Time

var syncStoreWait = 3 * time.Second // a variable for the tests only

const storeAwayFor = time.Minute

// whileStoreAnswers runs one listing of the sync, or answers errStoreAway without it.
func (s *Service) whileStoreAnswers(ctx context.Context, s3 map[string]any, now time.Time, list func(context.Context) error) error {
	key := s.serviceID + " " + digStr(s3, "endpoint")
	if since, ok := storeAwaySince.Load(key); ok && now.Sub(since.(time.Time)) < storeAwayFor {
		return errStoreAway
	}
	wait, cancel := context.WithTimeout(ctx, syncStoreWait)
	defer cancel()
	err := list(wait)
	// A caller who left says nothing about the store, and neither does a refusal, which another database may not get.
	if errors.Is(err, errStoreAway) && !errors.Is(err, errStoreRefused) && ctx.Err() == nil {
		storeAwaySince.Store(key, now)
	}
	return err
}

// syncedMariaDBBackup is lastMariaDBBackup for the sync.
func (s *Service) syncedMariaDBBackup(ctx context.Context, projectID, dbID string, s3 map[string]any, now time.Time) map[string]any {
	last := map[string]any{"phase": "unknown"}
	_ = s.whileStoreAnswers(ctx, s3, now, func(ctx context.Context) (err error) {
		last, err = s.lastMariaDBBackup(ctx, projectID, dbID, s3)
		return err
	})
	return last
}

// lostRestoreFile says that the backup a new database is being made from left the store before the operator was done
// reading it, "" in every other case. The operator can be told a time, not a file, and each instance reads the store by
// itself, one after the other. An expiry takes the files oldest first, so normally there is no older one left either, and
// the operator then waits for ever. mariadb is the operator's object of the new database.
func (s *Service) lostRestoreFile(ctx context.Context, projectID string, mariadb, values map[string]any, now time.Time) string {
	from, _ := values["restore"].(map[string]any)
	name, source := digStr(from, "backupName"), digStr(from, "sourceId")
	if name == "" || source == "" {
		return ""
	}
	conditions, _ := dig(mariadb, "status", "conditions").([]any)
	for _, c := range conditions {
		if c, _ := c.(map[string]any); digStr(c, "type") == "Initialized" && digStr(c, "status") == "True" {
			return ""
		}
	}
	s3 := map[string]any{"credsSecret": from["credsSecret"]}
	if block, ok := from["s3"].(map[string]any); ok {
		maps.Copy(s3, block)
	}
	var files []storedBackup
	if err := s.whileStoreAnswers(ctx, s3, now, func(ctx context.Context) (err error) {
		files, err = s.mariaDBFiles(ctx, projectID, source, s3)
		return err
	}); err != nil || slices.ContainsFunc(files, func(f storedBackup) bool { return f.name == name }) {
		return ""
	}
	return "The backup this database is made from (" + name + ") left the store before it was read to its end, so this database may never start, or have older data. Restore another backup, and delete this database"
}

// MariaDBRestorePoint picks the file a restore of from will read and answers its name and the second it started, before
// anything is written: the operator takes the newest file up to restoreFrom.targetTime without a word about which, and
// waits for ever when there is none. Given that second, it takes this very file while it is there; lostRestoreFile says
// when it is not any more.
func (s *Service) MariaDBRestorePoint(ctx context.Context, projectID string, from RestoreSource) (name, at string, err error) {
	files, err := s.mariaDBFiles(ctx, projectID, from.SourceID, nil) // the provider's store: CheckRestoreSource compared them
	if errors.Is(err, errStoreAway) {
		return "", "", restoreStoreAway()
	}
	if err != nil {
		return "", "", err
	}
	var limit time.Time
	newest := from.BackupName == "" && from.TargetTime == ""
	switch {
	case from.BackupName != "":
		limit, _ = mariaDBFileTime(from.BackupName) // Validate read it
	case from.TargetTime != "":
		if limit, err = time.Parse(time.RFC3339, from.TargetTime); err != nil {
			return "", "", err
		}
	}
	i := slices.IndexFunc(files, func(f storedBackup) bool { return newest || !f.at.After(limit) })
	switch {
	case from.BackupName != "" && (i < 0 || files[i].name != from.BackupName):
		next := "There is no older one"
		if i >= 0 {
			next = "The next older one is " + files[i].name
		}
		return "", "", conflict("restore: the backup " + from.BackupName + " is not in the store any more. " + next)
	case len(files) == 0:
		return "", "", conflict("restore: the source database has no backup yet. Take a backup first, wait until it is completed, then restore")
	case i < 0:
		return "", "", conflict("restore: the source database has no backup from " + from.TargetTime + " or before. The oldest one is from " + files[len(files)-1].at.Format(time.RFC3339))
	}
	return files[i].name, files[i].at.Format(time.RFC3339), nil
}

func restoreStoreAway() *httpx.HTTPError {
	return httpx.NewError(http.StatusServiceUnavailable, http.StatusServiceUnavailable,
		"restore: the backup store does not answer, so nothing was created. Try again in a moment")
}
