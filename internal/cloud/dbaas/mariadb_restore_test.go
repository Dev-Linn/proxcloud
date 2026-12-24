package dbaas

import (
	"strings"
	"testing"
)

// A restore lands on a backup of the source, with one instance and with three.
func TestChartMariaDBRestore(t *testing.T) {
	const source = "pc-d-0abc1234"
	const instant = "2026-11-01T09:30:00Z"
	cfg := testConfig()
	cfg.Backup = BackupConfig{Endpoint: "https://s3.example.com:9000", Bucket: "db-backups", Prefix: "region/backup"}

	for _, tc := range []struct {
		name           string
		targetReplicas int
		targetTime     string
	}{
		{"at a time into three instances", 3, instant},
		{"the newest backup into one instance", 1, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec := chartSpec(EngineMariaDB, tc.targetReplicas)
			spec.RestoreFrom = &RestoreSource{SourceID: source, TargetTime: tc.targetTime}
			checkReferences := func(raw any) {
				t.Helper()
				s3, _ := raw.(map[string]any)
				for field, key := range map[string]string{"accessKeyIdSecretKeyRef": "AWS_ACCESS_KEY_ID", "secretAccessKeySecretKeyRef": "AWS_SECRET_ACCESS_KEY"} {
					if digStr(s3, field, "name") != BackupSecretName(spec.ID) || digStr(s3, field, "key") != key {
						t.Errorf("%s must refer to the target's own backup Secret and key", field)
					}
				}
			}
			byKind := map[string]map[string]any{}
			for _, doc := range renderChart(t, BuildValues(cfg, spec)) {
				kind := digStr(doc, "kind")
				switch kind {
				case "MariaDB", "PhysicalBackup", "PointInTimeRecovery":
					if byKind[kind] != nil {
						t.Fatalf("multiple %s objects for one restored database", kind)
					}
					byKind[kind] = doc
				}
			}

			db := byKind["MariaDB"]
			if digStr(db, "metadata", "name") != spec.ID || dig(db, "spec", "replicas") != tc.targetReplicas {
				t.Fatal("missing MariaDB for the requested target and replica count")
			}
			boot, ok := dig(db, "spec", "bootstrapFrom").(map[string]any)
			if !ok {
				t.Fatal("missing bootstrapFrom")
			}
			if got, present := boot["targetRecoveryTime"]; present != (tc.targetTime != "") || (present && got != tc.targetTime) {
				t.Errorf("targetRecoveryTime = %v, requested %q", got, tc.targetTime)
			}
			if boot["pointInTimeRecoveryRef"] != nil || boot["backupContentType"] != "Physical" ||
				digStr(boot, "s3", "prefix") != cfg.Backup.Prefix+"/"+source || digStr(boot, "s3", "bucket") != cfg.Backup.Bucket {
				t.Errorf("expected physical restore from the source folder, got %v", boot)
			}

			checkReferences(boot["s3"])
			prefix := cfg.Backup.Prefix + "/" + spec.ID
			backup := byKind["PhysicalBackup"]
			checkReferences(dig(backup, "spec", "storage", "s3"))
			if !strings.HasPrefix(digStr(backup, "metadata", "name"), spec.ID+"-b-") ||
				digStr(backup, "spec", "mariaDbRef", "name") != spec.ID ||
				digStr(backup, "spec", "storage", "s3", "bucket") != cfg.Backup.Bucket ||
				digStr(backup, "spec", "storage", "s3", "prefix") != prefix {
				t.Errorf("expected a new physical backup for %s under %s", spec.ID, prefix)
			}
			archive := byKind["PointInTimeRecovery"]
			if tc.targetReplicas > 1 {
				checkReferences(dig(archive, "spec", "storage", "s3"))
			}
			if tc.targetReplicas == 1 {
				if archive != nil {
					t.Error("single target must not archive binlogs")
				}
			} else if digStr(archive, "metadata", "name") != spec.ID+"-pitr" ||
				digStr(archive, "spec", "physicalBackupRef", "name") != digStr(backup, "metadata", "name") ||
				digStr(archive, "spec", "storage", "s3", "bucket") != cfg.Backup.Bucket ||
				digStr(archive, "spec", "storage", "s3", "prefix") != prefix+"-binlog" {
				t.Errorf("expected the target's own binlog archive under %s-binlog", prefix)
			}
		})
	}
}
